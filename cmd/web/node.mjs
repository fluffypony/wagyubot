// Runs the browser build in Node, as the page's worker does, and prints how the
// recorded day went: node cmd/web/node.mjs <wasm_exec.js> <bot.wasm> <day.bin> <budget> <risk>
import { readFile } from "node:fs/promises";
import { pathToFileURL } from "node:url";

const [exec, wasm, day, budget, risk] = process.argv.slice(2);
await import(pathToFileURL(exec));
const go = new Go();
const { instance } = await WebAssembly.instantiate(await readFile(wasm), go.importObject);
go.run(instance);
const bot = globalThis.wagyubot;
const wrong = bot.tape(new Uint8Array(await readFile(day)));
if (wrong) throw new Error(wrong);
bot.replay(+budget, risk);
let out;
do out = bot.step(3600);
while (!out.done);
console.log(out.summary);
process.exit(0);
