// What history.dang's commands call, and the element its follow makes.

export function push({ to }) {
  history.pushState(null, "", target(to));
  return address();
}

export function replace({ to }) {
  history.replaceState(history.state, "", target(to));
  return address();
}

export function begin() {
  if (!customElements.get("dang-address")) customElements.define("dang-address", Follower);
}

const text = () => location.search + location.hash;

function address() {
  const query = Object.create(null);
  for (const [name, value] of new URLSearchParams(location.search)) (query[name] ??= []).push(value);
  let fragment = location.hash.slice(1);
  try {
    fragment = decodeURIComponent(fragment);
  } catch {
    // It is as it is written, then.
  }
  return { text: text(), query, fragment };
}

// target is the URL to names, if it is of this page: the same path, so that
// loading it again finds the app.
function target(to) {
  let url;
  try {
    url = new URL(to, location.href);
  } catch {}
  if (url?.origin !== location.origin || url.pathname !== location.pathname) {
    throw Object.assign(new Error(`${to} isn't an address of this page: it can only change the query and the fragment`), { name: "AddressError" });
  }
  // An empty one goes, with its ? or #.
  for (const part of ["search", "hash"]) url[part] = url[part];
  return url;
}

class Follower extends HTMLElement {
  static observedAttributes = ["shown"];

  connectedCallback() {
    addEventListener("popstate", this);
    this.compare();
  }

  disconnectedCallback() {
    removeEventListener("popstate", this);
  }

  attributeChangedCallback() {
    this.compare();
  }

  // Every one is told, also of the address shown: it is an entry of its own.
  handleEvent() {
    this.tell();
  }

  // compare tells the app where the page is, if it shows another address. It does
  // once the view that said so is all there, since an event is of the view on the
  // page. That happens when the page starts; when it is one the browser kept, whose
  // app has moved on; and when the page has moved while a view was on its way.
  compare() {
    queueMicrotask(() => {
      if (this.isConnected && this.getAttribute("shown") !== text()) this.tell();
    });
  }

  tell() {
    this.value = JSON.stringify(address());
    this.dispatchEvent(new Event("change", { bubbles: true }));
  }
}
