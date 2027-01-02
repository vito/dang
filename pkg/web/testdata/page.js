// Opens a page of a running host and runs its scripts, app.js and client.js as
// they are served, in a DOM just big enough for them: what client_test.go
// drives, one line of JS at a time.
//
//   node page.js http://localhost:8080/ [embed]
//
// Each line of stdin is the body of an async function, JSON text, run in the
// page; its result is printed as a line of JSON, {"value": ...} or {"error":
// ...}. The page has, besides what the scripts use:
//
//   fire(path, type, {value, checked, key, version}): fires a DOM event at the
//     element with that data-path, as if from the view of the given version
//     (input edits a field, for the change it fires if it has the focus);
//   html(): the view; until(text): waits for the view to contain it;
//   effects: the storage commands performed, in order; errors: what was
//   reported; warnings: what was warned of; storage: what is stored.
const vm = require("vm");

const VOID = new Set("area base br col embed hr img input link meta source track wbr".split(" "));
const ENTITIES = { amp: "&", lt: "<", gt: ">", quot: '"', apos: "'" };
const decode = (s) =>
  s.replace(/&(?:#x([0-9a-f]+)|#(\d+)|(\w+));/gi, (m, hex, dec, name) =>
    hex ? String.fromCodePoint(parseInt(hex, 16)) : dec ? String.fromCodePoint(+dec) : ENTITIES[name] ?? m,
  );
const encode = (s) => s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

class Node {
  static ELEMENT_NODE = 1;
  static TEXT_NODE = 3;
  parentNode = null;
  childNodes = [];
  get parentElement() {
    return this.parentNode instanceof Element ? this.parentNode : null;
  }
  appendChild(n) {
    n.remove();
    n.parentNode = this;
    this.childNodes.push(n);
    return n;
  }
  insertBefore(n, next) {
    if (!next) return this.appendChild(n);
    n.remove();
    n.parentNode = this;
    this.childNodes.splice(this.childNodes.indexOf(next), 0, n);
    return n;
  }
  remove() {
    if (!this.parentNode) return;
    this.leave();
    this.parentNode.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1);
    this.parentNode = null;
  }
  replaceWith(n) {
    n.remove();
    this.leave();
    this.parentNode.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1, n);
    n.parentNode = this.parentNode;
    this.parentNode = null;
  }
  // As in Chromium, a field that was edited and has the focus fires change as
  // it is taken from the page, where it still is then.
  leave() {
    const el = document.activeElement;
    for (let n = el; n; n = n.parentNode) {
      if (n !== this) continue;
      document.activeElement = null;
      if (el.edited) {
        el.edited = false;
        el.dispatchEvent({ type: "change", preventDefault() {} });
      }
      return;
    }
  }
  get textContent() {
    return this.childNodes.map((n) => n.textContent).join("");
  }
  set textContent(s) {
    for (const n of [...this.childNodes]) n.remove();
    this.appendChild(new Text(s));
  }
}

class Text extends Node {
  nodeType = Node.TEXT_NODE;
  nodeName = "#text";
  constructor(s) {
    super();
    this.nodeValue = s;
  }
  get textContent() {
    return this.nodeValue;
  }
  get outerHTML() {
    return encode(this.nodeValue);
  }
}

class Element extends Node {
  nodeType = Node.ELEMENT_NODE;
  attrs = new Map();
  listeners = [];
  style = {};
  constructor(tag) {
    super();
    this.tagName = this.nodeName = tag.toUpperCase();
    this.dataset = new Proxy(this, {
      get: (el, k) => el.getAttribute(dataName(k)) ?? undefined,
      set: (el, k, v) => (el.setAttribute(dataName(k), v), true),
    });
    if (tag === "template") this.content = new Node();
  }
  get attributes() {
    return [...this.attrs].map(([name, value]) => ({ name, value }));
  }
  hasAttribute(k) {
    return this.attrs.has(k);
  }
  getAttribute(k) {
    return this.attrs.get(k) ?? null;
  }
  setAttribute(k, v) {
    this.attrs.set(k, String(v));
  }
  removeAttribute(k) {
    this.attrs.delete(k);
  }
  get id() {
    return this.getAttribute("id") ?? "";
  }
  set id(v) {
    this.setAttribute("id", v);
  }
  get type() {
    return this.getAttribute("type") ?? "text";
  }
  // What a field holds is what it was set to, or else what it starts with.
  get value() {
    if (!["INPUT", "TEXTAREA", "SELECT", "BUTTON"].includes(this.tagName)) return undefined;
    return this.held ?? (this.tagName === "TEXTAREA" ? this.textContent : this.getAttribute("value") ?? "");
  }
  set value(v) {
    this.held = String(v);
  }
  get checked() {
    return this.ticked ?? this.hasAttribute("checked");
  }
  set checked(v) {
    this.ticked = v;
  }
  get firstElementChild() {
    return this.childNodes.find((n) => n instanceof Element) ?? null;
  }
  set innerHTML(html) {
    const into = this.content ?? this;
    for (const n of [...into.childNodes]) n.remove();
    parse(html, into);
  }
  get innerHTML() {
    return this.childNodes.map((n) => n.outerHTML).join("");
  }
  get outerHTML() {
    const tag = this.tagName.toLowerCase();
    const attrs = this.attributes.map(({ name, value }) => ` ${name}="${encode(value)}"`).join("");
    return `<${tag}${attrs}>` + (VOID.has(tag) ? "" : this.innerHTML + `</${tag}>`);
  }
  addEventListener(type, f) {
    this.listeners.push([type, f]);
  }
  dispatchEvent(ev) {
    ev.target = this;
    for (let el = this; el; el = el.parentElement) {
      for (const [type, f] of el.listeners) if (type === ev.type) f(ev);
    }
  }
  focus() {
    document.activeElement = this;
  }
  *descendants() {
    for (const n of this.childNodes) {
      if (n instanceof Element) {
        yield n;
        yield* n.descendants();
      }
    }
  }
}

const dataName = (k) => "data-" + String(k).replace(/[A-Z]/g, (c) => "-" + c.toLowerCase());

const parse = (html, root) => {
  let at = root;
  const token = /<!--[\s\S]*?-->|<!\w[^>]*>|<\/([\w-]+)\s*>|<([\w-]+)((?:\s+[^\s=>\/]+(?:="[^"]*")?)*)\s*\/?>|([^<]+)/g;
  for (const [, close, open, attrs, text] of html.matchAll(token)) {
    if (close) {
      at = at.parentNode ?? root;
    } else if (open) {
      const el = new Element(open);
      for (const [, k, v] of attrs.matchAll(/([^\s=]+)(?:="([^"]*)")?/g)) el.setAttribute(k, decode(v ?? ""));
      at.appendChild(el);
      if (!VOID.has(open)) at = el;
    } else if (text) {
      at.appendChild(new Text(decode(text)));
    }
  }
};

const root = new Element("html");
const document = {
  activeElement: null,
  createElement: (tag) => new Element(tag),
  getElementById: (id) => [...root.descendants()].find((el) => el.id === id) ?? null,
  // Selectors of a tag, ids and classes: "input.new-todo".
  querySelector: (selector) => {
    const [, tag, rest] = /^([\w-]*)((?:[.#][\w-]+)*)$/.exec(selector);
    const parts = rest.match(/[.#][\w-]+/g) ?? [];
    const has = (el, p) => (p[0] === "#" ? el.id === p.slice(1) : (el.getAttribute("class") ?? "").split(" ").includes(p.slice(1)));
    return [...root.descendants()].find((el) => (!tag || el.tagName === tag.toUpperCase()) && parts.every((p) => has(el, p))) ?? null;
  },
  get body() {
    return document.querySelector("body");
  },
};

const errors = [];
const report = (...what) => errors.push(what.map((e) => (e && e.stack) || (typeof e === "object" ? JSON.stringify(e) : String(e))).join(" "));
const warnings = [];
const effects = [];
const storage = {};

(async () => {
  const base = process.argv[2];
  const load = async (path) => {
    const res = await fetch(new URL(path, base));
    if (!res.ok) throw new Error(`GET ${path}: ${res.status} ${await res.text()}`);
    return res.text();
  };
  parse(await load("/"), root);

  const page = {
    document,
    Node,
    effects,
    errors,
    warnings,
    storage,
    console: { log() {}, warn: (...what) => warnings.push(what.map(String).join(" ")), error: report },
    reportError: report,
    performance,
    setTimeout,
    location: { href: base },
    fetch: (url, init) => fetch(new URL(url, base), init),
    localStorage: {
      getItem: (k) => {
        effects.push("load " + k);
        return storage[k] ?? null;
      },
      setItem: (k, v) => {
        effects.push(`save ${k}=${v}`);
        storage[k] = String(v);
      },
    },
    html: () => document.getElementById("app").innerHTML,
    until: async (text) => {
      for (const end = Date.now() + 10000; !page.html().includes(text); ) {
        if (Date.now() > end) throw new Error(`the view never had ${text}:\n${page.html()}\nerrors: ${errors.join("\n")}`);
        await new Promise((r) => setTimeout(r, 5));
      }
    },
    fire: (path, type, { value, checked, key, version } = {}) => {
      const app = document.getElementById("app");
      const el = [...app.descendants()].find((el) => el.dataset.path === path);
      if (!el) throw new Error(`nothing at ${path}:\n${page.html()}`);
      if (value !== undefined) el.value = value;
      if (checked !== undefined) el.checked = checked;
      const now = app.firstElementChild.dataset.version;
      if (version !== undefined) app.firstElementChild.dataset.version = version;
      const ev = { type, key, preventDefault() {} };
      if (type === "input") el.edited = true;
      if (type === "change") el.edited = false;
      el.dispatchEvent(ev);
      // Left as it is if handling the event rendered another view.
      if (version !== undefined && app.firstElementChild.dataset.version === String(version)) app.firstElementChild.dataset.version = now;
    },
  };
  if (process.argv[3] === "embed") {
    // An embedder stands in for the server and storage (window.dangEmbed):
    // the page itself reaches neither, as in a sandboxed frame.
    page.dangEmbed = { fetch: page.fetch, storage: page.localStorage };
    const past = () => {
      throw new Error("the page reached past its embedder");
    };
    page.fetch = past;
    Object.defineProperty(page, "localStorage", { get: past });
  }
  page.window = page;
  vm.createContext(page);
  for (const el of [...root.descendants()]) {
    const src = el.tagName === "SCRIPT" && el.getAttribute("src");
    // A script's top-level names are the page's, as a browser's are; its
    // const and let aren't window's, so app.js assigns with var.
    if (src) vm.runInContext(await load(src), page, { filename: src });
  }

  const lines = require("readline").createInterface({ input: process.stdin });
  for await (const line of lines) {
    let out;
    try {
      out = { value: (await vm.runInContext(`(async () => { ${JSON.parse(line)} })()`, page)) ?? null };
    } catch (err) {
      out = { error: String((err && err.message) || err) };
    }
    process.stdout.write(JSON.stringify(out) + "\n");
  }
  process.exit(0);
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
