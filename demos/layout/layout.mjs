// What layout.dang's commands call. A page loads this file whole, as commands.js,
// so it imports nothing; what it answers with is data, never an element.
export const measure = ({ selector }) => bounds(find(selector));

export function viewport() {
  const { clientWidth: width, clientHeight: height } = document.documentElement;
  return { width, height, scrollX, scrollY };
}

export function bringIntoView({ selector }) {
  const el = find(selector);
  el.scrollIntoView({ block: "nearest", inline: "nearest", behavior: "instant" });
  return bounds(el);
}

export function focusOn({ selector }) {
  const el = find(selector);
  el.focus();
  if (document.activeElement !== el) throw failure("NotFocusableError", `${selector} can't take the focus`);
  return selector;
}

// What ends the wait of each element that has one.
const waits = new WeakMap();

export function focusLeaves({ selector }) {
  const el = find(selector);
  waits.get(el)?.(false);
  const { activeElement: now, body } = document;
  if (now && now !== body && !el.contains(now)) return true;
  return new Promise((resolve) => {
    const end = (left) => {
      el.removeEventListener("focusout", out);
      waits.delete(el);
      resolve(left);
    };
    const out = ({ relatedTarget: to }) => {
      // Nothing gets it if the visitor clicks on what takes none, or if the
      // whole window loses it, which gives it back later.
      if (to ? !el.contains(to) : document.hasFocus()) end(true);
    };
    el.addEventListener("focusout", out);
    waits.set(el, end);
  });
}

function find(selector) {
  const el = document.querySelector(selector);
  if (!el) throw failure("NotFoundError", `nothing matches ${selector}`);
  return el;
}

function bounds(el) {
  const { x, y, width, height } = el.getBoundingClientRect();
  return { x, y, width, height };
}

const failure = (name, message) => Object.assign(new Error(message), { name });
