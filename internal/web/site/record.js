// The record: what happened, what traded, and what the news said.
import { $, h, svg } from "./dom.js";
import { get } from "./api.js";
import { money, signed, coins, change, when, tone } from "./format.js";

const HXMR = "@1193";
const WHO = { bot: "Bot", you: "You", agent: "Agent", news: "News" };
const LEVELS = ["", "Notice", "Urgent"];
const WEIGHTS = ["Noise", "Worth knowing", "Serious", "Critical"];
const TIERS = ["", "Official", "Press", "Rumour"];
const HOURS = [48, 168, 720, 2160];

// What Monero did an hour and a day after an item, or has done so far.
function since(n, now) {
  const lines = [[n.hour, 3600e3, "in 1 h"], [n.day, 86400e3, "in 24 h"]].filter(([move]) => move !== undefined)
    .map(([move, after, name], i) => h("span", { class: i ? "sub" : "" }, `${change(move)} ${now - n.time < after ? "so far" : name}`));
  return lines.length ? lines : "";
}

export function record() {
  const panel = $("record");
  const more = $("load-more");
  const tabs = [...document.querySelectorAll("[role=tab]")];
  let tab = "journal";
  let level = 0;
  const count = { journal: 30, trades: 25, news: 0 }; // for news the step in HOURS
  let mark = ""; // what the shown list was made from
  let asked = 0;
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
    async news() {
      const hours = HOURS[count.news];
      const list = await get(`/api/news?hours=${hours}&weight=${level}&n=300`);
      return {
        full: count.news < HOURS.length - 1,
        rows: list,
        empty: last?.controls.news === "off" ? "Attention to news is off, so the bot reads none." : `No ${level ? "important " : ""}news in the last ${hours / 24} days.`,
        head: ["Published", "Source", "Item", "Rating", "Monero since", "The bot", "The agent"],
        cells: (n) => [
          when(n.time),
          [n.source, h("span", { class: "sub" }, TIERS[n.tier] || "")],
          /^https:\/\//.test(n.url) ? h("a", { href: n.url, target: "_blank", rel: "noopener noreferrer" }, n.title) : n.title,
          h("span", { class: `tag ${n.weight >= 3 ? "bad" : n.weight === 2 ? "warn" : ""}` }, WEIGHTS[n.weight]),
          since(n, last?.time),
          n.did || "Nothing",
          n.verdict ? [n.verdict[0].toUpperCase() + n.verdict.slice(1), n.note && h("span", { class: "sub" }, n.note)] : "",
        ],
      };
    },
  };

  async function load() {
    const wanted = tab;
    asked = Date.now();
    const view = await views[wanted]();
    if (wanted !== tab) return;
    more.hidden = !view.full;
    // A link that somebody is on stays theirs when the list is built again.
    const on = panel.contains(document.activeElement) && document.activeElement.getAttribute("href");
    if (!view.rows.length) {
      panel.replaceChildren(h("p", { class: "empty" }, view.empty));
      return;
    }
    panel.replaceChildren(h("table", { class: `records ${wanted}`, role: "table" },
      h("thead", { role: "rowgroup" }, h("tr", { role: "row" }, view.head.map((t) => h("th", { scope: "col", role: "columnheader" }, t)))),
      h("tbody", { role: "rowgroup" }, view.rows.map((row) => h("tr", { role: "row" },
        view.cells(row).map((c, i) => h("td", { role: "cell", "data-label": view.head[i] }, c)))))));
    if (on) panel.querySelector(`a[href="${CSS.escape(on)}"]`)?.focus({ preventScroll: true });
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
    if (tab === "news") count.news++;
    else count[tab] = Math.min(500, count[tab] * 2);
    reload();
  });

  return (state) => {
    last = state;
    const next = { journal: `${state.latest}`, trades: `${state.money.fills} ${state.money.hedges}`, news: `${state.latest} ${state.controls.news}` }[tab] + ` ${state.mode} ${tab}`;
    // News arrive without a line in the journal, so look again now and then.
    if (next === mark && !(tab === "news" && Date.now() - asked > 60000)) return;
    mark = next;
    reload();
  };
}
