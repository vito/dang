export const echo = async (args) => (await import("./other.mjs")).other(args);
