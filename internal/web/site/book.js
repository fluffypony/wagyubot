// The book: what others offer around the fair price, and where our orders wait.
// Distances are from the fair price in bps, blue is who buys and orange who sells.
import { $, h, svg, changed } from "./dom.js";
import { money, round, bps, coins } from "./format.js";
import { ticks, tooltip, table, tableView } from "./chart.js";

const SPANS = [50, 75, 100, 150, 200, 300, 500, 1000, 2000];
const LABEL = 92; // width of an order's label
const ROW = 40; // and its height
const PLOT = 180;
const AXIS = 44;

export function book() {
  const host = $("book");
  const legend = h("p", { class: "legend" },
    h("span", null, h("span", { class: "swatch buy" }), "Others waiting to buy"),
    h("span", null, h("span", { class: "swatch sell" }), "Others waiting to sell"),
    h("span", null, h("span", { class: "pin-key" }), "Your orders"));
  const plot = h("div", { class: "plot" });
  const empty = h("p", { class: "empty", hidden: true });
  const note = h("p", { class: "quiet book-note" });
  const { view, body } = tableView("Show as a table");
  host.append(legend, plot, empty, note, view);
  const tip = tooltip(plot);

  let last; // the state that is drawn
  let drawn = 0;
  let reading = false; // a pointer is on the chart
  const wide = holding(SPANS[2]);
  const tall = holding(0);

  function draw(state) {
    const { market: m, orders } = state;
    const width = host.clientWidth; // the plot itself may still be hidden
    const ready = m.fair > 0 && (m.bids.length > 0 || m.asks.length > 0);
    empty.hidden = ready;
    plot.hidden = legend.hidden = view.hidden = note.hidden = !ready;
    empty.textContent = state.phase === "starting" ? "The picture appears when the bot has read the market." : "No prices from the exchange right now.";
    plot.querySelector("svg")?.remove();
    tip.hide();
    if (!ready || !width) return;

    const away = (px) => (px / m.fair - 1) * 1e4;
    const furthest = Math.max(40, ...orders.map((o) => Math.abs(away(o.px)) * 1.25));
    const span = wide(SPANS.find((s) => s >= furthest) || SPANS.at(-1));

    // What a market order would meet on the way out from the best price.
    const side = (levels) => {
      let usd = 0;
      return levels.map(([px, sz]) => ({ x: away(px), px, sz, usd: (usd += px * sz) })).filter((l) => Math.abs(l.x) <= span);
    };
    const bids = side(m.bids);
    const asks = side(m.asks);
    const deepest = Math.max(100, ...bids.map((l) => l.usd), ...asks.map((l) => l.usd));
    const most = tall(nice(deepest));

    // Labels stack where orders are close to each other.
    const pad = 6;
    const x = (v) => pad + ((v + span) / (2 * span)) * (width - 2 * pad);
    const rows = [];
    const pins = orders
      .map((o) => ({ ...o, x: x(away(o.px)) }))
      .sort((a, b) => a.x - b.x)
      .map((o) => {
        const left = Math.max(0, Math.min(width - LABEL, o.x - LABEL / 2));
        let row = rows.findIndex((end) => end + 4 <= left);
        if (row < 0) row = rows.length;
        rows[row] = left + LABEL;
        return { ...o, left, row };
      });
    const head = 30 + Math.max(2, rows.length) * ROW;
    const height = head + PLOT + AXIS;
    const base = head + PLOT;
    const y = (usd) => base - (usd / most) * (PLOT - 16);

    // Stairs that rise away from the fair price. Past the last level that the exchange
    // shows, the line goes on faintly: there is at least this much.
    const stairs = (levels, edge) => {
      if (!levels.length) return null;
      let line = `M${x(levels[0].x)} ${base}`;
      let height = base;
      for (const [i, l] of levels.entries()) {
        if (i) line += `H${x(l.x)}`;
        height = y(l.usd);
        line += `V${height}`;
      }
      const end = x(levels.at(-1).x);
      return { line, fill: `${line}V${base}Z`, beyond: `M${end} ${height}H${x(edge)}`, wash: `M${end} ${height}H${x(edge)}V${base}H${end}Z` };
    };
    const area = (levels, edge, cls) => {
      const s = stairs(levels, edge);
      return s && svg("g", { class: cls }, svg("path", { class: "fill", d: s.fill }), svg("path", { class: "wash", d: s.wash }),
        svg("path", { class: "line", d: s.line }), svg("path", { class: "beyond", d: s.beyond }));
    };

    const step = span / (width < 560 ? 2 : 4);
    const axis = [];
    for (let v = -span; v <= span + 0.1; v += step) {
      const anchor = v <= -span ? "start" : v >= span ? "end" : "middle";
      const label = Math.abs(v) < 0.1 ? "fair" : `${v > 0 ? "+" : "\u2212"}${Math.round(Math.abs(v))} bps`;
      axis.push(svg("text", { class: "tick", x: x(v), y: base + 18, "text-anchor": anchor }, label));
    }

    const chart = svg("svg", { width, height, role: "img", "aria-label": describe(state, away) },
      area(bids, -span, "buy"),
      area(asks, span, "sell"),
      ticks(0, most, 2).slice(1).filter((v) => y(v) > head + 6).map((v) => [
        svg("line", { class: "grid", x1: 0, x2: width, y1: y(v), y2: y(v) }),
        svg("text", { class: "tick", x: width - 2, y: y(v) - 4, "text-anchor": "end" }, compact(v)),
      ]),
      svg("line", { class: "zero", x1: 0, x2: width, y1: base, y2: base }),
      svg("line", { class: "fair", x1: x(0), x2: x(0), y1: 22, y2: base }),
      svg("text", { class: "fair-label", x: x(0), y: 14, "text-anchor": "middle" }, `Fair price ${money(m.fair)}`),
      pins.map((o) => {
        const top = 24 + o.row * ROW;
        const buy = o.side === "buy";
        return svg("g", { class: `pin ${o.side}` },
          svg("line", { x1: o.x, x2: o.x, y1: top + ROW - 6, y2: base }),
          svg("circle", { cx: o.x, cy: base, r: 5 }),
          svg("rect", { x: o.left + 0.5, y: top + 0.5, width: LABEL - 1, height: ROW - 7, rx: 7 }),
          svg("text", { class: "what", x: o.left + LABEL / 2, y: top + 14, "text-anchor": "middle" }, `${buy ? "Buy" : "Sell"} ${round(o.usd)}`),
          svg("text", { class: "earns", x: o.left + LABEL / 2, y: top + 27, "text-anchor": "middle" }, o.exit ? "selling out" : `earns ${money(o.earns)}`));
      }),
      svg("text", { class: "way", x: 0, y: height - 6 }, width < 560 ? "\u2190 cheaper: we buy" : "\u2190 cheaper than fair: here the bot buys"),
      svg("text", { class: "way", x: width, y: height - 6, "text-anchor": "end" }, width < 560 ? "we sell: dearer \u2192" : "here the bot sells: dearer than fair \u2192"),
      svg("line", { class: "cross", visibility: "hidden", y1: head, y2: base }),
    );
    plot.append(chart);

    const cross = chart.querySelector(".cross");
    const read = (e) => {
      reading = true;
      const v = ((e.offsetX - pad) / (width - 2 * pad)) * 2 * span - span;
      const pin = pins.find((o) => e.offsetX >= o.left && e.offsetX <= o.left + LABEL && e.offsetY >= 24 + o.row * ROW && e.offsetY < 24 + (o.row + 1) * ROW);
      cross.setAttribute("visibility", pin ? "hidden" : "visible");
      cross.setAttribute("x1", e.offsetX);
      cross.setAttribute("x2", e.offsetX);
      if (pin) {
        return tip.show(e.offsetX, e.offsetY + 12, `Your ${pin.side === "buy" ? "buy" : "sell"} order, ${bps(Math.abs(away(pin.px)))} ${away(pin.px) < 0 ? "below" : "above"} fair`,
          [[money(pin.px), `for ${coins(pin.sz)} HXMR`], [money(pin.earns), "earned if it fills"]]);
      }
      const at = (levels, within) => levels.filter(within).at(-1)?.usd || 0;
      const buy = at(bids, (l) => l.x >= v);
      const sell = at(asks, (l) => l.x <= v);
      tip.show(e.offsetX, head, `${bps(Math.abs(v))} ${v < 0 ? "below" : "above"} fair, ${money(m.fair * (1 + v / 1e4))}`,
        [[round(Math.round(buy)), "waiting to buy this far", "buy"], [round(Math.round(sell)), "waiting to sell this far", "sell"]]);
    };
    chart.addEventListener("pointermove", read);
    chart.addEventListener("pointerdown", read);
    chart.addEventListener("pointerleave", () => {
      reading = false;
      cross.setAttribute("visibility", "hidden");
      tip.hide();
    });
    if (view.open) rowsOf(state);
  }

  // What the orders mean when one side or both are missing.
  function say(state) {
    const has = (s) => state.orders.some((o) => o.side === s);
    let words = "1 bps is a hundredth of a percent. ";
    if (state.unsure) words = `Hyperliquid has not confirmed yet which of the bot's orders are in the market. ${words}`;
    else if (!state.orders.length) words = `The bot has no orders in the market right now. ${words}`;
    else if (!has("sell")) words = `No sell order yet: the bot has no HXMR to sell. ${words}`;
    else if (!has("buy")) words = `No buy order: the bot holds as much HXMR as it may, or something holds it back. ${words}`;
    note.textContent = words + "Earnings are estimates for a fill that is hedged and sold at the fair price, after fees.";
  }

  function rowsOf(state) {
    const { market: m } = state;
    const away = (px) => `${px < m.fair ? "\u2212" : "+"}${bps(Math.abs(px / m.fair - 1) * 1e4)}`;
    const ours = state.orders.map((o) => [`Your ${o.side} order`, money(o.px), away(o.px), coins(o.sz), money(o.earns)]);
    const theirs = (levels, name) => levels.map(([px, sz]) => [name, money(px), away(px), coins(sz), ""]);
    body.replaceChildren(table("Orders around the fair price", ["Order", "Price", "From fair", "HXMR", "Earns"],
      [...ours, ...theirs(m.bids, "Others buy"), ...theirs(m.asks, "Others sell")]));
  }
  view.addEventListener("toggle", () => view.open && last && rowsOf(last));

  let width = 0;
  new ResizeObserver(() => {
    if (host.clientWidth !== width) {
      width = host.clientWidth;
      if (last) draw(last);
    }
  }).observe(host);

  return (state) => {
    const { market: m, orders } = state;
    say(state);
    // At most once a second, and not while somebody reads a value off it.
    if (Date.now() - drawn < 900 || reading) return;
    if (!changed("book", [state.phase, state.unsure, m.fair.toFixed(2), m.bids, m.asks, orders.map((o) => [o.side, o.px, o.sz])])) return;
    drawn = Date.now();
    last = state;
    draw(state);
  };
}

function describe(state, away) {
  const orders = state.orders.map((o) => `${o.side} ${round(o.usd)} at ${bps(Math.abs(away(o.px)))} ${away(o.px) < 0 ? "below" : "above"}`);
  return `Order book around the fair price of ${money(state.market.fair)}. ` + (orders.length ? `Your orders: ${orders.join("; ")}.` : state.unsure ? "Your orders are not known right now." : "You have no orders.") + " The table below has all numbers.";
}

// A scale that grows at once and shrinks only after a while, so that it does not jump.
function holding(start) {
  let value = start;
  let low = 0;
  return (want) => {
    const now = Date.now();
    if (want >= value * 0.6) low = 0;
    else low ||= now;
    if (want > value || (low && now - low > 60000)) {
      value = want;
      low = 0;
    }
    return value;
  };
}

function nice(v) {
  const mag = 10 ** Math.floor(Math.log10(v));
  return [1, 1.5, 2, 3, 4, 5, 6, 8, 10].find((s) => s * mag >= v) * mag;
}

const compact = (v) => "$" + v.toLocaleString("en-US", { notation: "compact", maximumFractionDigits: 1 });
