// A service for this app, which keeps what it is sent in memory, and serves the
// app from the same origin, as the app's requests need. It serves a built site,
//
//   dang build --target web demos/web/sightings -o site
//   node demos/web/sightings/service.mjs site
//
// or, with its URL, a dang serve, in either mode:
//
//   dang serve demos/web/sightings
//   node demos/web/sightings/service.mjs http://localhost:8080

import { readFile } from "node:fs/promises";
import { createServer, request } from "node:http";
import { extname, join, normalize } from "node:path";
import { fileURLToPath } from "node:url";

// service answers a request of path, with query and the text of its body.
export function service() {
  const kept = [
    { id: "b1", species: "Heron", place: "pond" },
    { id: "b2", species: "Owl", place: "wood" },
  ];
  // The id of what came with each key: with the same one, it is the same again.
  const ids = new Map();
  const respond = (method, path, query, type, body) => {
    if (path !== "/api/sightings") return [404, { reason: "there is nothing here" }];
    if (method === "GET") {
      const places = query.getAll("place");
      const asked = (place) => places.length === 0 || places.includes(place);
      return [200, { sightings: kept.filter((s) => asked(s.place)), warnings: asked("marsh") ? ["nobody has been to the marsh this week"] : [] }];
    }
    if (method !== "POST") return [405, { reason: `it takes no ${method}` }];
    if (type !== "application/json") return [415, { reason: "it takes JSON" }];
    const { key, species, place } = JSON.parse(body);
    if (!place) return [422, { reason: "a sighting needs a place" }];
    if (!ids.has(key)) {
      ids.set(key, `b${kept.length + 1}`);
      kept.push({ id: ids.get(key), species, place });
    }
    return [201, { id: ids.get(key) }];
  };
  return { kept, respond };
}

// asked is the URL a request asks for here, or null unless what it asks for is a
// path and query and nothing else, as a browser sends them: no URL, "//host" or
// "..", which servers read differently.
function asked(req) {
  try {
    const url = new URL(req.url, "http://site");
    return url.pathname === req.url.split("?")[0] && !req.url.includes("#") ? url : null;
  } catch {
    return null;
  }
}

// site serves the app: the files of a directory, or what a URL serves.
export function site(from) {
  if (/^https?:/.test(from)) {
    const upstream = new URL(from);
    if (upstream.href !== `http://${upstream.host}/`) throw new Error(`${from} must be http:// and a host, with no path`);
    return (req, res) => {
      if (!asked(req)) return res.writeHead(400).end();
      // dang serve answers what is addressed to it, and no other host.
      const headers = { ...req.headers, host: upstream.host };
      // Only the path is the request's: where it goes was settled above.
      const on = request(upstream, { method: req.method, headers, path: req.url }, (reply) => {
        // The connection to the page is another.
        const { connection, "keep-alive": alive, ...rest } = reply.headers;
        res.writeHead(reply.statusCode, rest);
        reply.pipe(res);
      });
      on.on("error", () => res.destroy());
      req.pipe(on);
    };
  }
  const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css" };
  return async (req, res) => {
    const url = asked(req);
    if (!url) return res.writeHead(400).end();
    const path = normalize(url.pathname);
    try {
      const body = await readFile(join(from, path.endsWith("/") ? `${path}index.html` : path));
      res.writeHead(200, { "Content-Type": types[extname(path)] ?? "text/html" }).end(body);
    } catch {
      res.writeHead(404).end();
    }
  };
}

export async function text(req) {
  req.setEncoding("utf8");
  let body = "";
  for await (const chunk of req) body += chunk;
  return body;
}

// both is a server of the service, and of the app from where site takes it.
export function both(from) {
  const { respond } = service();
  const app = site(from);
  return createServer(async (req, res) => {
    const url = asked(req);
    if (!url?.pathname.startsWith("/api/")) return app(req, res);
    let status, answer;
    try {
      [status, answer] = respond(req.method, url.pathname, url.searchParams, req.headers["content-type"], await text(req));
    } catch (err) {
      [status, answer] = [400, { reason: err.message }];
    }
    res.writeHead(status, { "Content-Type": "application/json" }).end(JSON.stringify(answer));
  });
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  both(process.argv[2]).listen(8000, "localhost", () => console.log("the app and its service are on http://localhost:8000"));
}
