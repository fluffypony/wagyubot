// Serves the website from its sources, for work on it: node site/serve.mjs [port]
// The engine of /try is built with Go when it is first asked for; restart to rebuild.
import { execFile } from "node:child_process";
import { createServer } from "node:http";
import { mkdtemp, readFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { extname, join, normalize } from "node:path";
import { promisify } from "node:util";

const here = import.meta.dirname;
const types = { ".html": "text/html", ".css": "text/css", ".js": "text/javascript", ".svg": "image/svg+xml", ".woff2": "font/woff2", ".png": "image/png", ".webp": "image/webp", ".md": "text/markdown", ".txt": "text/plain", ".sh": "text/plain", ".ps1": "text/plain", ".wasm": "application/wasm" };
const port = +process.argv[2] || 8124;

const run = promisify(execFile);
let engine;
/** Builds what cmd/release puts beside the page: the wasm and the script of its Go. */
async function build() {
  const to = join(await mkdtemp(join(tmpdir(), "wagyubot-try-")), "try.wasm");
  const env = { ...process.env, CGO_ENABLED: "0", GOOS: "js", GOARCH: "wasm" };
  await run("go", ["build", "-trimpath", "-ldflags", "-s -w", "-o", to, "./cmd/web"], { cwd: join(here, ".."), env });
  const root = (await run("go", ["env", "GOROOT"], { cwd: join(here, "..") })).stdout.trim();
  return { "/try/try.wasm": to, "/try/wasm_exec.js": join(root, "lib/wasm/wasm_exec.js") };
}

/** The headers that _headers gives a path, so that its policy is tried out too. */
async function headers(path) {
  const out = {};
  let applies = false;
  for (const line of (await readFile(join(here, "src/_headers"), "utf8")).split("\n")) {
    if (line.startsWith("#") || !line.trim()) continue;
    if (!line.startsWith(" ")) applies = new RegExp("^" + line.replace(/\./g, "\\.").replace(/\*/g, ".*") + "$").test(path);
    else if (applies && line.trim().startsWith("! ")) delete out[line.trim().slice(2)];
    else if (applies) {
      const at = line.indexOf(":");
      out[line.slice(0, at).trim()] = line.slice(at + 1).trim();
    }
  }
  // There is no https here.
  out["Content-Security-Policy"] = out["Content-Security-Policy"].replace("; upgrade-insecure-requests", "");
  delete out["Strict-Transport-Security"];
  return out;
}

createServer(async (req, res) => {
  const asked = new URL(req.url, "http://x").pathname;
  let path = normalize(decodeURIComponent(asked));
  if (path.endsWith("/")) path += "index.html";
  else if (!extname(path)) path += ".html";
  let file = path.startsWith("/brand/") ? join(here, "../internal/web/site", path) : join(here, "src", path);
  try {
    if (path === "/try/try.wasm" || path === "/try/wasm_exec.js") file = (await (engine ??= build()))[path];
    const body = await readFile(file);
    const type = (types[extname(path)] ?? "application/octet-stream") + (extname(path) === ".wasm" ? "" : "; charset=utf-8");
    res.writeHead(200, { ...(await headers(asked)), "Content-Type": type, "Cache-Control": "no-store" }).end(body);
  } catch (e) {
    if (e.stderr) {
      engine = undefined;
      console.error(e.stderr);
    }
    res.writeHead(404).end("not here");
  }
}).listen(port, "127.0.0.1", () => console.log(`http://127.0.0.1:${port}`));
