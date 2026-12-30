export const echo = async (args) => {
  const { other } = await import("https://example.com/other.mjs");
  return other(args);
};
