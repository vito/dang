// The client side of a web app (pkg/web, dang serve): delivers DOM events
// to the visitor's runtime, and morphs the HTML it answers with into the
// page.
//
// The runtime is on the server unless the page carries the app compiled to
// JS (app.js, which defines window.Dang): then it runs here, and an event
// never leaves the page.
(() => {
  const app = document.getElementById("app");
  const visitor = app.dataset.visitor;

  // An embedder may stand in for the server and the page's storage: the
  // docs' live demos run the runtime in WebAssembly (pkg/web's Visit), in
  // a frame of their own. window.dangEmbed.fetch then takes what would be
  // posted to the server, answering as it would, and .storage takes
  // localStorage's getItem and setItem.
  const embed = window.dangEmbed;
  const post = (url, init) => (embed ? embed.fetch(url, init) : fetch(url, init));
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
  // now.
  const version = () => Number(app.firstElementChild?.dataset.version || 0);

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

  const render = (html) => {
    const next = document.createElement("template");
    next.innerHTML = html;
    morphChildren(app, next.content);
  };

  // The commands the app emitted (Web's Cmd), [{id, module, name, args}],
  // performed once the view they came with is rendered. A command that
  // answers calls answer(id, result), result JSON text. A query (Web's
  // fetch) is sent from where the runtime is: query(cmd) sends it. So is a
  // mutation (Web's send), the same way.
  //
  // Each command is performed once: a runtime hands over the commands of
  // its last step only (an event or an answer that changes nothing hands
  // over none), perform is called once with them, and nothing here sends a
  // request again, whatever becomes of it: a mutation is not to be
  // repeated, and whether one whose response was lost ran is not known.
  const perform = (cmds, answer, query) => {
    for (const cmd of cmds) {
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
          console.error("unknown command", cmd);
      }
    }
  };

  let send;
  if (window.Dang) {
    // In the page: fire the event on the compiled runtime and render its
    // view, synchronously. Timings go to window.dangStats, the last
    // thousand updates'.
    const stats = (window.dangStats = { start: 0, ready: 0, updates: [] });
    let t0 = performance.now();
    let runtime = window.Dang.app;
    const answer = (id, result) => {
      runtime = runtime.answer(id, result);
      render(runtime.html);
      perform(JSON.parse(runtime.commands), answer, query);
    };
    // A query's request (Web's Query.request) posts to the host, which
    // sends it on with the import's credentials; the response answers it,
    // or, failing that, a GraphQL error saying why. A mutation's request
    // posts the same way, in one fetch that is never tried again: failing
    // to hear back answers it with an error, though it may have run.
    const query = (cmd) => {
      const api = JSON.parse(cmd.args).api;
      const failed = (msg) => JSON.stringify({ data: null, errors: [{ message: "GraphQL request to " + api + " failed: " + msg }] });
      post("/graphql/" + encodeURIComponent(api), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: cmd.args,
      })
        .then(async (res) => (res.ok ? res.text() : failed(res.status + " " + (await res.text()).trim())))
        .catch((err) => failed(err && err.message !== undefined ? err.message : String(err)))
        .then((result) => answer(cmd.id, result));
    };
    render(runtime.html);
    stats.ready = performance.now();
    stats.start = stats.ready - t0;
    perform(JSON.parse(runtime.commands), answer, query);
    send = (ev) => {
      const t0 = performance.now();
      runtime = runtime.fire(ev.version, ev.path, ev.type, ev.value, ev.checked, ev.key);
      const t1 = performance.now();
      const html = runtime.html;
      const t2 = performance.now();
      render(html);
      const t3 = performance.now();
      stats.updates.push({ fire: t1 - t0, html: t2 - t1, morph: t3 - t2 });
      if (stats.updates.length > 1000) stats.updates.shift();
      perform(JSON.parse(runtime.commands), answer, query);
    };
  } else {
    // On the server: events go one at a time, in order. A view is applied
    // only when no newer event is waiting: the server has seen everything
    // typed so far, so the last answer is the page as it should be, and an
    // older one would undo keystrokes it hasn't seen.
    // Commands come with the page and with each view, in the JSON body
    // beside it; their answers queue up like events.
    const queue = [];
    let busy = false;
    send = (ev) => {
      queue.push(["/event", ev]);
      if (!busy) pump();
    };
    const answer = (id, result) => {
      queue.push(["/answer", { id, result }]);
      if (!busy) pump();
    };
    // A query is sent from the server too, where the runtime is, and a
    // mutation: its id is posted once, and the server sends a command's
    // request once however often it is asked (see server.go's perform).
    const query = (cmd) => {
      queue.push(["/perform", { id: cmd.id }]);
      if (!busy) pump();
    };
    const pump = async () => {
      busy = true;
      while (queue.length) {
        const [route, body] = queue.shift();
        try {
          const res = await post(route + "?visitor=" + visitor, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(body),
          });
          if (!res.ok) {
            console.error(await res.text());
            // The server forgot this page's runtime (it was idle too long,
            // or the server restarted): nothing more will reach it.
            if (res.status === 410) {
              expired();
              queue.length = 0;
              break;
            }
            continue;
          }
          const { html, commands } = await res.json();
          if (!queue.length) render(html);
          perform(commands, answer, query);
        } catch (err) {
          console.error(err);
        }
      }
      busy = false;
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
