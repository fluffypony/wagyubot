// The record: what happened, and what traded.
import { $, h } from "./dom.js";
import { get } from "./api.js";
import { money, signed, coins, when, tone } from "./format.js";

const HXMR = "@1193";
const WHO = { bot: "Bot", you: "You", agent: "Agent", news: "News" };
const LEVELS = ["", "Notice", "Urgent"];
export function record() {
  const panel = $("record");
  const more = $("load-more");
  const tabs = [...document.querySelectorAll("[role=tab]")];
  let tab = "journal";
  let level = 0;
  const count = { journal: 30, trades: 25 };
  let mark = ""; // what the shown list was made from
  let last;

  const views = {
    async journal() {
      const list = await get(`/api/journal?level=${level}&n=${count.journal}`);
      return {
        full: list.length === count.journal && count.journal < 500,
        rows: list,
        empty: level ? "Nothing important has happened." : "The journal is empty.",
        head: ["Time", "Who", "What happened"],
        cells: (e) => [when(e.time), WHO[e.who] || e.who,
          [e.level > 0 && h("span", { class: `tag ${e.level === 2 ? "bad" : "warn"}` }, LEVELS[e.level]), e.text]],
      };
    },
    async trades() {
      const list = await get(`/api/fills?n=${count.trades}`);
      return {
        full: list.length === count.trades && count.trades < 500,
        rows: list,
        empty: "No trades yet. The first one comes when somebody takes one of the bot's orders.",
        head: ["Time", "Trade", "Amount", "Price", "Value", "Fee", "Against fair"],
        cells: (f) => [
          when(f.time),
          [h("span", { class: `side ${f.side > 0 ? "buy" : "sell"}` }), `${f.side > 0 ? "Bought" : "Sold"} ${f.coin === HXMR ? "HXMR" : "XMR, hedge"}`, f.mode === "paper" && last?.mode === "live" && h("span", { class: "tag" }, "Paper")],
          coins(f.sz), money(f.px), money(f.px * f.sz), money(f.feeUsd), h("span", { class: tone(f.gain) }, signed(f.gain)),
        ],
      };
    },
  };

  async function load() {
    const wanted = tab;
    const view = await views[wanted]();
    if (wanted !== tab) return;
    more.hidden = !view.full;
    if (!view.rows.length) {
      panel.replaceChildren(h("p", { class: "empty" }, view.empty));
      return;
    }
    panel.replaceChildren(h("table", { class: `records ${wanted}`, role: "table" },
      h("thead", { role: "rowgroup" }, h("tr", { role: "row" }, view.head.map((t) => h("th", { scope: "col", role: "columnheader" }, t)))),
      h("tbody", { role: "rowgroup" }, view.rows.map((row) => h("tr", { role: "row" },
        view.cells(row).map((c, i) => h("td", { role: "cell", "data-label": view.head[i] }, c)))))));
  }
  const reload = () => load().catch((error) => panel.replaceChildren(h("p", { class: "empty" }, error.message)));

  function choose(next, focus) {
    tab = next.id.slice(4);
    for (const t of tabs) {
      t.setAttribute("aria-selected", String(t === next));
      t.tabIndex = t === next ? 0 : -1;
    }
    panel.setAttribute("aria-labelledby", next.id);
    $("filter").hidden = tab === "trades";
    if (focus) next.focus();
    panel.replaceChildren();
    more.hidden = true;
    reload();
  }
  for (const [i, t] of tabs.entries()) {
    t.addEventListener("click", () => choose(t));
    t.addEventListener("keydown", (e) => {
      const way = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
      if (way) choose(tabs[(i + way + tabs.length) % tabs.length], true);
    });
  }
  $("filter").addEventListener("change", (e) => {
    level = Number(e.target.value);
    reload();
  });
  more.addEventListener("click", () => {
    count[tab] = Math.min(500, count[tab] * 2);
    reload();
  });

  return (state) => {
    last = state;
    const next = { journal: `${state.latest}`, trades: `${state.money.fills} ${state.money.hedges}` }[tab] + ` ${state.mode} ${tab}`;
    if (next === mark) return;
    mark = next;
    reload();
  };
}
