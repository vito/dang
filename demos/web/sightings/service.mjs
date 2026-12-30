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

// site serves the app: the files of a directory, or what a URL serves.
export function site(from) {
  if (/^http:/.test(from)) {
    return (req, res) => {
      // dang serve answers what is addressed to it, and no other host.
      const headers = { ...req.headers, host: new URL(from).host };
      const on = request(new URL(req.url, from), { method: req.method, headers }, (reply) => {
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
    const path = normalize(new URL(req.url, "http://site").pathname);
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

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const { respond } = service();
  const app = site(process.argv[2]);
  createServer(async (req, res) => {
    const { pathname, searchParams } = new URL(req.url, "http://site");
    if (!pathname.startsWith("/api/")) return app(req, res);
    let status, answer;
    try {
      [status, answer] = respond(req.method, pathname, searchParams, req.headers["content-type"], await text(req));
    } catch (err) {
      [status, answer] = [400, { reason: err.message }];
    }
    res.writeHead(status, { "Content-Type": "application/json" }).end(JSON.stringify(answer));
  }).listen(8000, "localhost", () => console.log("the app and its service are on http://localhost:8000"));
}
