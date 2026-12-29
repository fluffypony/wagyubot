// Seven distances, what each pays on paper, and which one the bot uses.
import { $, h, changed } from "./dom.js";
import { bps } from "./format.js";
import { table, tableView } from "./chart.js";

export function ladder() {
  const host = $("ladder");
  const note = h("p", { class: "quiet" });
  const columns = h("ol", { class: "ladder" });
  const { view, body } = tableView("Show as a table");
  const real = h("p", {});
  host.append(real, columns, note, view);

  return (state) => {
    const l = state.ladder;
    const rungs = l.rungs || [];
    real.textContent = state.real || "";
    real.hidden = !state.real;
    if (!changed("ladder", [rungs.map((r) => [r.pays.toFixed(0), r.away.toFixed(0), r.fills]), l.at, l.rest])) return;
    const high = Math.max(0, ...rungs.map((r) => r.pays));
    const low = Math.min(0, ...rungs.map((r) => r.pays));
    const whole = high - low || 1;
    columns.style.setProperty("--zero", `${(high / whole) * 100}%`);
    columns.replaceChildren(...rungs.map((r, i) => {
      const used = i === l.at && !l.rest;
      const size = (Math.abs(r.pays) / whole) * 100;
      const bar = h("span", { class: `rung-bar ${r.pays < 0 ? "down" : "up"}` });
      bar.style.height = `${size}%`;
      bar.style.top = `${r.pays < 0 ? (high / whole) * 100 : ((high - r.pays) / whole) * 100}%`;
      const value = h("span", { class: "rung-value" }, `${r.pays < 0 ? "\u2212" : ""}${Math.abs(Math.round(r.pays))}`);
      value.style.top = `${((high - Math.max(0, r.pays)) / whole) * 100}%`;
      return h("li", { class: used ? "used" : "", "aria-current": used ? "true" : null },
        h("div", { class: "rung-plot" }, bar, value),
        h("span", { class: "rung-away" }, bps(r.away)),
        h("span", { class: "rung-fills" }, String(r.fills), h("i", {}, r.fills === 1 ? " trade" : " trades")),
        h("span", { class: "rung-used" }, used ? "In use" : ""));
    }));
    note.textContent = "Each column is what that distance has paid a day, in bps of the budget (100 bps is 1%). The estimate starts from a replay of two weeks in December 2026 and learns from the paper trades below. Tomorrow may differ.";
    body.replaceChildren(table("Distances and what they pay", ["Distance now", "Pays a day, bps of budget", "Paper trades", "In use"],
      rungs.map((r, i) => [bps(r.away), r.pays.toFixed(0), String(r.fills), i === l.at && !l.rest ? "Yes" : ""])));
  };
}
