// The client side of demos/live: delivers DOM events to the visitor's
// runtime, and morphs the HTML it answers with into the page.
//
// The runtime is on the server unless the page carries the app compiled to
// JS (dang build --target js, which defines window.Dang): then it runs here,
// and an event never leaves the page.
(() => {
  const app = document.getElementById("app");
  const visitor = app.dataset.visitor;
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
  // now.
  const version = () => Number(app.firstElementChild?.dataset.version || 0);

  for (const type of types) {
    app.addEventListener(type, (ev) => {
      let el = ev.target;
      while (el && el !== app && !(el.dataset.on !== undefined && takes(el, ev))) {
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

  const render = (html) => {
    const next = document.createElement("template");
    next.innerHTML = html;
    morphChildren(app, next.content);
  };

  // The effects a component's commands (Cmd in demos/html) can name, by
  // module; any other module is imported by its URL. A call's arguments are
  // the command's, and what it returns (or resolves to) is the reply.
  const prefix = "dang-live:";
  const effects = {
    "live/storage": {
      load: (key) => {
        const saved = localStorage.getItem(prefix + key);
        return saved === null ? null : JSON.parse(saved);
      },
      save: (key, value) => localStorage.setItem(prefix + key, JSON.stringify(value)),
    },
    "live/dom": {
      focus: (selector) => app.querySelector(selector)?.focus(),
    },
  };

  // perform runs the commands an update issued (Runtime.requests, a JSON
  // array), after its view is on the page, and hands each reply to reply.
  const perform = (requests, reply) => {
    for (const req of JSON.parse(requests || "[]")) {
      (async () => {
        const mod = effects[req.module] ?? (await import(req.module));
        const result = await mod[req.name](...JSON.parse(req.args));
        if (req.replies) reply(req.id, JSON.stringify(result ?? null));
      })().catch((err) => console.error(req.module, req.name, err));
    }
  };

  let send;
  if (window.Dang) {
    // In the page: fire the event on the compiled runtime and render its
    // view, synchronously. Timings go to window.dangStats.
    const stats = (window.dangStats = { start: 0, ready: 0, updates: [] });
    let t0 = performance.now();
    let live = window.Dang.live;
    render(live.html);
    stats.ready = performance.now();
    stats.start = stats.ready - t0;
    const reply = (id, result) => {
      live = live.reply(id, result);
      render(live.html);
      perform(live.requests, reply);
    };
    perform(live.requests, reply);
    send = (ev) => {
      const t0 = performance.now();
      live = live.fire(ev.version, ev.path, ev.type, ev.value, ev.checked, ev.key);
      const t1 = performance.now();
      const html = live.html;
      const t2 = performance.now();
      render(html);
      const t3 = performance.now();
      stats.updates.push({ fire: t1 - t0, html: t2 - t1, morph: t3 - t2 });
      perform(live.requests, reply);
    };
  } else {
    // On the server: events and replies go one at a time, in order. A view
    // is applied only when nothing newer is waiting: the server has seen
    // everything typed so far, so the last answer is the page as it should
    // be, and an older one would undo keystrokes it hasn't seen. Every
    // answer's commands are performed, here.
    const queue = [];
    let busy = false;
    const post = (url, body) => {
      queue.push({ url, body });
      if (!busy) pump();
    };
    const reply = (id, result) => post("/reply?visitor=" + visitor + "&id=" + id, result);
    send = (ev) => post("/event?visitor=" + visitor, JSON.stringify(ev));
    const pump = async () => {
      busy = true;
      while (queue.length) {
        const { url, body } = queue.shift();
        try {
          const res = await fetch(url, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body,
          });
          if (!res.ok) {
            console.error(await res.text());
            continue;
          }
          const update = await res.json();
          if (!queue.length) render(update.html);
          perform(JSON.stringify(update.requests), reply);
        } catch (err) {
          console.error(err);
        }
      }
      busy = false;
    };
    perform(app.dataset.requests, reply);
  }

  // Morphing keeps the elements the page has, so focus, the caret and
  // scroll positions survive an update.
  function morphChildren(from, to) {
    const old = [...from.childNodes];
    const now = [...to.childNodes];
    now.forEach((n, i) => (i < old.length ? morph(old[i], n) : from.appendChild(n)));
    old.slice(now.length).forEach((n) => n.remove());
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
    for (const { name } of [...x.attributes]) {
      if (!y.hasAttribute(name)) x.removeAttribute(name);
    }
    for (const { name, value } of [...y.attributes]) {
      if (x.getAttribute(name) !== value) x.setAttribute(name, value);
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
    } else if (x.tagName === "OPTION") {
      x.selected = y.hasAttribute("selected");
    }
    morphChildren(x, y);
  }
})();
