throw new Error("checking or compiling a program runs none of its JavaScript");

let writes = 0;

export function measure({ selector }) {
  const { width, height } = document.querySelector(selector).getBoundingClientRect();
  return { width, height };
}

export const write = ({ value }) => ++writes;

export { log as note, flash };

function log({ text }) {
  console.log(text);
}

function flash({ selector }) {
  document.querySelector(selector).animate([{ opacity: 0 }, { opacity: 1 }], 200);
}
