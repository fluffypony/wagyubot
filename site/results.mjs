// Makes the results of the replay on the website again and writes them into src/data.js:
//   node site/results.mjs <tape folder> [first day] [day after the last]
// cmd/lab/archive.sql says how to make a tape from the open record of Hyperliquid.
import { execFile } from "node:child_process";
import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { promisify } from "node:util";

const [tape, from = "2026-11-24", to = "2026-12-21"] = process.argv.slice(2);
if (!tape) {
  console.error("usage: node site/results.mjs <tape folder> [first day] [day after the last]");
  process.exit(2);
}
const run = promisify(execFile);
const lab = join(mkdtempSync(join(tmpdir(), "wagyubot-lab-")), "lab");
await run("go", ["build", "-o", lab, "./cmd/lab"], { cwd: join(import.meta.dirname, "..") });

/** Dollars per $1,000 of budget on each day, and how far the account fell in dollars. */
async function replay(risk, budget) {
  // A tape has no other orders to rest in front of, so nothing is given for a better place.
  const args = ["-tape", tape, "-from", from, "-to", to, "-adapt", "-each", "24h", "-risk", risk, "-budget", budget, "-set", "give=0", "-sweep", "edge=3.5"];
  const { stdout } = await run(lab, args);
  const days = [...stdout.matchAll(/^(\d\d-\d\d) 23:59\s+(.*?)\s*\|/gm)].map(([, day, bps]) => ({ day, usd: bps.split(/\s+/).map((v) => v / 10) }));
  const fall = +stdout.match(/^ladder .*\| ([\d.]+) \S+ \S+$/m)[1];
  // The fixed distance of -sweep comes first, then the account that follows the ladder, then its rungs.
  return { days: days.map((d) => d.day), account: days.map((d) => d.usd[1]), rungs: [1, 2, 3.5, 5, 7, 10, 14].map((edge, i) => [edge, cents(mean(days.map((d) => d.usd[2 + i])))]), fall };
}
const mean = (v) => v.reduce((a, b) => a + b, 0) / v.length;
const median = (v) => { const s = v.toSorted((a, b) => a - b), n = s.length >> 1; return s.length % 2 ? s[n] : (s[n - 1] + s[n]) / 2; };
const cents = (v) => +v.toFixed(2);

const risks = ["calm", "steady", "bold"], budgets = [1000, 3000, 10000, 25000]; // with more, the hedge would need a deeper market than the real one
const [byRisk, byBudget] = await Promise.all([
  Promise.all(risks.map((r) => replay(r, 1000))),
  Promise.all(budgets.map((b) => replay("steady", b))),
]);
const steady = byRisk[1];
const results = {
  days: steady.days,
  risk: Object.fromEntries(risks.map((r, i) => [r, byRisk[i].account.map(cents)])),
  fall: Object.fromEntries(risks.map((r, i) => [r, Math.round(byRisk[i].fall)])),
  rungs: steady.rungs,
  crowd: budgets.map((b, i) => [b, cents(mean(byBudget[i].account))]),
};
const file = join(import.meta.dirname, "src/data.js");
const before = readFileSync(file, "utf8");
const after = before.replace(/^export const results = .*;$/m, () => `export const results = ${JSON.stringify(results)};`);
writeFileSync(file, after);

for (const r of risks) {
  const v = results.risk[r], half = v.length >> 1;
  console.log(`${r}: average ${mean(v).toFixed(2)}, median ${median(v).toFixed(2)}, worst ${Math.min(...v)}, best ${Math.max(...v)}, days with a loss ${v.filter((x) => x < 0).length} of ${v.length}, largest fall ${results.fall[r]};`,
    `halves ${mean(v.slice(0, half)).toFixed(2)} and ${mean(v.slice(half)).toFixed(2)}, last seven days ${mean(v.slice(-7)).toFixed(2)}`);
}
console.log("by distance", JSON.stringify(results.rungs), "\nby budget", JSON.stringify(results.crowd));
