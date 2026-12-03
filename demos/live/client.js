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
    send = (ev) => {
      const t0 = performance.now();
      live = live.fire(ev.version, ev.path, ev.type, ev.value, ev.checked, ev.key);
      const t1 = performance.now();
      const html = live.html;
      const t2 = performance.now();
      render(html);
      const t3 = performance.now();
      stats.updates.push({ fire: t1 - t0, html: t2 - t1, morph: t3 - t2 });
    };
  } else {
    // On the server: events go one at a time, in order. A view is applied
    // only when no newer event is waiting: the server has seen everything
    // typed so far, so the last answer is the page as it should be, and an
    // older one would undo keystrokes it hasn't seen.
    const queue = [];
    let busy = false;
    send = (ev) => {
      queue.push(ev);
      if (!busy) pump();
    };
    const pump = async () => {
      busy = true;
      while (queue.length) {
        const ev = queue.shift();
        try {
          const res = await fetch("/event?visitor=" + visitor, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(ev),
          });
          const body = await res.text();
          if (!res.ok) {
            console.error(body);
            continue;
          }
          if (!queue.length) render(body);
        } catch (err) {
          console.error(err);
        }
      }
      busy = false;
    };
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
