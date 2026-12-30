// What layout.dang's commands call. A page loads this file whole, as commands.js,
// so it imports nothing; what it answers with is data, never an element.
export function measure({ selector }) {
  const el = document.querySelector(selector);
  if (!el) throw new Error(`nothing matches ${selector}`);
  const { x, y, width, height } = el.getBoundingClientRect();
  return { x, y, width, height };
}
