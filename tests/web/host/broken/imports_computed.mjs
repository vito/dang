const file = "./other.mjs";
export const echo = async (args) => (await import(file)).other(args);
