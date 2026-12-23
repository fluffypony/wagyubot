// Serves the website from its sources, for work on it: node site/serve.mjs [port]
import { createServer } from "node:http";
import { readFile } from "node:fs/promises";
import { extname, join, normalize } from "node:path";

const here = import.meta.dirname;
const types = { ".html": "text/html", ".css": "text/css", ".js": "text/javascript", ".svg": "image/svg+xml", ".woff2": "font/woff2", ".png": "image/png", ".webp": "image/webp", ".md": "text/markdown", ".txt": "text/plain", ".sh": "text/plain", ".ps1": "text/plain" };
const port = +process.argv[2] || 8124;
createServer(async (req, res) => {
  let path = normalize(decodeURIComponent(new URL(req.url, "http://x").pathname));
  if (path.endsWith("/")) path += "index.html";
  else if (!extname(path)) path += ".html";
  const file = path.startsWith("/brand/") ? join(here, "../internal/web/site", path) : join(here, "src", path);
  try {
    const body = await readFile(file);
    res.writeHead(200, { "Content-Type": (types[extname(path)] ?? "application/octet-stream") + "; charset=utf-8", "Cache-Control": "no-store" }).end(body);
  } catch {
    res.writeHead(404).end("not here");
  }
}).listen(port, "127.0.0.1", () => console.log(`http://127.0.0.1:${port}`));
