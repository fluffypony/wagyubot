// Where the profit came from, what the bot holds, and how near the loss limits are.
import { $, h, icon, changed, text } from "./dom.js";
import { money, signed, round, coins, tone } from "./format.js";

const PARTS = [
  ["capture", "Spread", "Bought below the fair price and sold above it"],
  ["premium", "Premium", "HXMR held while its premium over Monero moved"],
  ["price", "Monero price", "Price moves on what was not hedged"],
  ["hedge", "Hedging", "The price paid for the hedges"],
  ["funding", "Funding", "Paid to you for holding the hedge"],
  ["fees", "Fees", "Paid to Hyperliquid"],
];

export function balance() {
  return (state) => {
    const { known, cap, hxmrUsd } = state.money;
    if (!known) return unread();
    bars(state.money);
    holdings(state.money, state.mode, state.market.xmr);
    meters(state.money);
    // What it holds now can be more than it may buy: after a lower budget, or a stop.
    const over = hxmrUsd >= cap + 1 ? " That is what it holds now, more than it may buy." : "";
    text($("worst"), `If HXMR became worthless, you would lose up to ${round(Math.max(cap, hxmrUsd))}.${over}`);
  };
}

// Before the bot has read the prices and the account, zeros would be wrong.
function unread() {
  for (const id of ["parts", "meters"]) if (changed(id, null)) $(id).replaceChildren(h("p", { class: "quiet" }, "Not known yet."));
  hold(["USDC", "HXMR", "Hedge"].map((name) => [name, "\u2013"]));
  text($("worst"), "");
}

function hold(rows) {
  if (changed("holdings", rows)) $("holdings").replaceChildren(...rows.map(([name, value]) => h("div", null, h("dt", null, name), h("dd", null, value))));
}

function bars(m) {
  const values = PARTS.map(([key]) => m.parts[key]);
  if (!changed("parts", [...values.map((v) => v.toFixed(2)), m.profit.toFixed(2)])) return;
  const low = Math.min(0, ...values);
  const high = Math.max(0, ...values);
  const whole = high - low || 1;
  const zero = (-low / whole) * 100;
  $("parts").replaceChildren(
    h("ul", { class: "parts" },
      PARTS.map(([, name, meaning], i) => {
        const v = values[i];
        const size = (Math.abs(v) / whole) * 100;
        const bar = h("span", { class: `part-bar ${v < 0 ? "down" : "up"}` });
        bar.style.left = `${v < 0 ? zero - size : zero}%`;
        bar.style.width = `${size}%`;
        const axis = h("span", { class: "part-zero" });
        axis.style.left = `${zero}%`;
        return h("li", null,
          h("span", { class: "part-name" }, name),
          h("span", { class: `part-value ${tone(v)}` }, signed(v)),
          h("span", { class: "part-track", "aria-hidden": "true" }, Math.abs(v) >= 0.005 && bar, axis),
          h("span", { class: "part-meaning" }, meaning));
      })),
    h("p", { class: "total" }, h("span", null, "Together"), h("span", { class: tone(m.profit) }, signed(m.profit))),
  );
}

function holdings(m, mode, xmr) {
  const bare = Math.abs(m.bare);
  const rows = [
    ["USDC", money(m.usdc)],
    ["HXMR", m.hxmr ? `${coins(m.hxmr)} worth ${money(m.hxmrUsd)}` : "None"],
    ["Hedge", m.perp ? `${m.perp < 0 ? "Short" : "Long"} ${coins(Math.abs(m.perp))} XMR` : "None"],
    ["Exposed to the Monero price", bare < 0.5 ? money(0) : `${money(bare)} ${m.bare > 0 ? "long" : "short"}`],
  ];
  // Behind a hedge too small to trade stands all the margin, and the figure says nothing.
  if (Math.abs(m.perp) * xmr >= 10 && m.room > 0) rows.push(["Hedge closes by force if Monero", `${m.perp < 0 ? "rises" : "falls"} ${Math.round(m.room * 100)}%`]);
  if (mode === "live" && m.account) rows.push(["Account", `${m.account.slice(0, 6)}\u2026${m.account.slice(-4)}`]);
  hold(rows);
}

// What really happens at each limit is in internal/risk; say exactly that.
function meters(m) {
  const list = [
    ["Lost from today's best", m.dayLoss, m.dayLossMax, (max) => `At ${max} it buys no more HXMR until the loss is less than half of that.`],
    ["Below the best ever", m.totalLoss, m.totalLossMax, (max) => `At ${max} it buys no more HXMR until the loss is less than half of that. If the loss stays above ${max} for half an hour, it sells everything and stops until you clear the alarm.`],
  ];
  if (!changed("meters", list.map(([, v, max]) => [v.toFixed(2), max.toFixed(2)]))) return;
  $("meters").replaceChildren(...list.map(([name, value, max, then]) => {
    const share = max > 0 ? value / max : 0;
    const state = share >= 1 ? ["bad", "Limit reached"] : share >= 0.6 ? ["warn", "Close"] : ["", ""];
    const fill = h("span", { class: "meter-fill" });
    fill.style.transform = `scaleX(${Math.min(1, share)})`;
    return h("div", { class: `meter ${state[0]}` },
      h("p", null, h("span", null, name), h("span", null, state[1] && h("em", null, icon("alert"), state[1]), `${money(value)} of ${round(max)}`)),
      h("div", { class: "meter-track", role: "meter", "aria-label": name, "aria-valuemin": 0, "aria-valuemax": max.toFixed(2), "aria-valuenow": Math.min(value, max).toFixed(2), "aria-valuetext": `${money(value)} of ${round(max)}` }, fill),
      h("p", { class: "quiet" }, then(round(max))));
  }));
}
