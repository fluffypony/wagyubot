// Puts the website together: node site/build.mjs <release folder> <new folder>
// The release folder is what cmd/release made. The new folder is what wrangler uploads.
import { cpSync, existsSync, mkdirSync, readdirSync } from "node:fs";
import { join } from "node:path";

const [release, out] = process.argv.slice(2);
if (!release || !out) {
  console.error("usage: node site/build.mjs <release folder> <new folder>");
  process.exit(2);
}
if (existsSync(out)) {
  console.error(`${out} exists already. Name a new folder.`);
  process.exit(1);
}

const here = import.meta.dirname;
mkdirSync(join(out, "releases"), { recursive: true });
cpSync(join(here, "src"), out, { recursive: true });
cpSync(join(here, "../internal/web/site/brand"), join(out, "brand"), { recursive: true });
for (const name of readdirSync(release)) {
  // The installers are at the root, the engine of /try with its page, the rest are releases.
  const to = name.startsWith("install.") ? "" : name === "try.wasm" || name === "wasm_exec.js" ? "try" : "releases";
  cpSync(join(release, name), join(out, to, name));
}
for (const name of ["index.html", "guide.html", "install.md", "install.sh", "install.ps1", "releases/latest.json", "releases/latest.json.sig", "try.html", "try/day.bin", "try/try.wasm", "try/wasm_exec.js"]) {
  if (!existsSync(join(out, name))) {
    console.error(`${name} is missing.`);
    process.exit(1);
  }
}
console.log(out);
