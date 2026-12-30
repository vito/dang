// What page.dang's commands call.

// Whether reveal has yet to go to the fragment. It no longer does once the page is
// scrolled, by the visitor or by the browser: the listener goes with that, or
// with reveal, whichever is first.
let due = false;
const scrolled = () => (due = false);

export function here() {
  const [load] = performance.getEntriesByType("navigation");
  const returning = load?.type === "back_forward" || load?.type === "reload";
  due = !returning && location.hash.length > 1;
  if (due) addEventListener("scroll", scrolled, { once: true });
  const query = Object.create(null);
  for (const [name, value] of new URLSearchParams(location.search)) (query[name] ??= []).push(value);
  return { query, fragment: decoded(), returning };
}

export function reveal() {
  removeEventListener("scroll", scrolled);
  // The app may have taken it out of the address since.
  if (!due || location.hash.length < 2) return (due = false);
  due = false;
  // As a browser looks for it: as it is written, then decoded.
  const el = document.getElementById(location.hash.slice(1)) ?? document.getElementById(decoded());
  if (!el) throw Object.assign(new Error(`nothing here is named ${decoded()}`), { name: "NotFoundError" });
  el.scrollIntoView({ behavior: "instant" });
  return true;
}

function decoded() {
  const fragment = location.hash.slice(1);
  try {
    return decodeURIComponent(fragment);
  } catch {
    return fragment;
  }
}
