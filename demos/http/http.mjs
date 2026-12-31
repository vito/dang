// What http.dang's commands call: each sends one request to the page's origin, and
// answers with what came back, as data.

export const get = ({ path, query, timeoutMs }) => send("GET", path, query, timeoutMs);
export const post = ({ path, bodyJson, timeoutMs }) => {
  // Only checked: it is sent as it was written. What is wrong with it isn't said,
  // since that would quote it.
  try {
    JSON.parse(bodyJson);
  } catch {
    throw failure("RequestError", "bodyJson must be JSON text");
  }
  return send("POST", path, [], timeoutMs, bodyJson);
};

// The requests on their way from this page, and how many there may be. A browser
// has six connections to a server over HTTP/1.1, and keeps what is past them
// waiting: a save behind six slow reads, and with dang serve --server what the
// visitor types. So one too many isn't sent, nor kept to send later, and one of
// the four is only for a write.
const active = { GET: 0, POST: 0 };
const MOST = 4;
const MOST_READS = 3;

async function send(method, path, query, timeoutMs, body) {
  const url = target(path);
  url.search = new URLSearchParams(query);
  // setTimeout takes a longer one for none.
  if (!(timeoutMs >= 1 && timeoutMs <= 2 ** 31 - 1)) throw failure("RequestError", "timeoutMs must be from 1 to 2147483647");
  const headers = { Accept: "application/json" };
  if (body !== undefined) headers["Content-Type"] = "application/json";

  const what = `${method} ${path}`;
  if (active.GET + active.POST >= MOST || (method === "GET" && active.GET >= MOST_READS)) {
    throw failure("RequestError", `${what}: not sent, as the page is busy waiting for other requests`);
  }
  // Nothing from here to the try may throw: its finally gives the place back.
  active[method]++;
  const abort = new AbortController();
  // Until the body is read, not only until the response starts.
  let late = false;
  const timer = setTimeout(() => {
    late = true;
    abort.abort();
  }, timeoutMs);
  let res;
  try {
    res = await fetch(url, {
      method,
      headers,
      body,
      mode: "same-origin",
      credentials: "same-origin",
      redirect: "manual",
      // A read is of what the service has now, and nothing of it is kept.
      cache: "no-store",
      signal: abort.signal,
    });
    if (res.type !== "opaqueredirect") return { status: res.status, statusText: res.statusText, body: await res.text() };
  } catch {
    if (late) throw failure("TimeoutError", `${what}: no whole response within ${timeoutMs} ms`);
    throw failure("NetworkError", res ? `${what}: the response, a ${res.status}, was cut off` : `${what}: no response`);
  } finally {
    clearTimeout(timer);
    active[method]--;
  }
  throw failure("RedirectError", `${what}: redirected, which isn't followed`);
}

// target is the URL of path, if that is the path of a URL of the page's origin
// exactly as a browser sends it: not one it would read as another host's
// ("//host", "/\host") or resolve to another path ("/a/../b", "/%2e%2e/b"), nor
// one with a query of its own. An encoded slash is refused too, since servers
// differ on whether it separates.
function target(path) {
  const { protocol, origin } = location;
  if (protocol !== "http:" && protocol !== "https:") throw failure("RequestError", "this page has no origin to send requests to");
  let url;
  try {
    url = new URL(path, origin);
  } catch {}
  if (url?.origin !== origin || url.pathname !== path || /%(2f|5c)/i.test(path)) {
    throw failure("RequestError", 'the path must be one of the page\'s origin as it is sent, like "/api/items", with no query, "..", or encoded slash');
  }
  return url;
}

const failure = (name, message) => Object.assign(new Error(message), { name });
