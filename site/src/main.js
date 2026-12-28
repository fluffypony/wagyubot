import "/copy.js";
import { Marble, pour, dropSize, lines } from "/brand/marble.js";
import { Market } from "/market.js";
import { results, notice, trades as old } from "/data.js";

const $ = (s) => document.querySelector(s);
const $$ = (s) => [...document.querySelectorAll(s)];
const still = matchMedia("(prefers-reduced-motion: reduce)");

const dollars = (x, digits = 2) => (x < 0 ? "\u2212$" : "$") + Math.abs(x).toLocaleString("en-US", { minimumFractionDigits: digits, maximumFractionDigits: digits });
const percent = (bps, digits = 2) => (Math.abs(bps) / 100).toFixed(digits) + "%";
const price = (x) => x.toFixed(2);

/* Install command: one tab for each system */

const tabs = $$(".tabs button");
function choose(tab, focus) {
  for (const t of tabs) {
    t.setAttribute("aria-selected", t === tab);
    t.tabIndex = t === tab ? 0 : -1;
  }
  $("#cmd").setAttribute("aria-labelledby", tab.id);
  $("#cmd-text").textContent = tab.dataset.cmd;
  if (focus) tab.focus();
}
for (const [i, t] of tabs.entries()) {
  t.addEventListener("click", () => choose(t));
  t.addEventListener("keydown", (e) => {
    const step = { ArrowRight: 1, ArrowLeft: -1 }[e.key];
    if (step) choose(tabs[(i + step + tabs.length) % tabs.length], true);
  });
}
if (/Windows/.test(navigator.userAgent)) {
  choose($("#tab-win"));
  $("#cmd-last").textContent = $("#tab-win").dataset.cmd;
}

/* SVG helpers */

function svg(tag, attrs = {}, ...kids) {
  const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  e.append(...kids);
  return e;
}

/** Draws a figure now and whenever its width changes. */
function figure(box, draw) {
  let width = 0;
  const run = () => {
    const w = box.clientWidth;
    const h = box.clientHeight;
    if (!w) return;
    const s = svg("svg", { viewBox: `0 0 ${w} ${h}`, "aria-hidden": "true" });
    draw(s, w, h);
    box.querySelector("svg")?.remove();
    box.prepend(s);
  };
  new ResizeObserver(() => {
    if (box.clientWidth !== width) {
      width = box.clientWidth;
      run();
    }
  }).observe(box);
  return run;
}

/* Hover texts. A finger covers the figure, so its text stays until the next touch. */
const gone = (tip) => (e) => e.pointerType === "touch" || (tip.hidden = true);
function hideTips(but) {
  for (const tip of document.querySelectorAll(".tip")) if (tip.parentElement !== but) tip.hidden = true;
}
document.addEventListener("pointerdown", (e) => hideTips(e.target.closest(".hit")?.ownerSVGElement.parentElement));
document.addEventListener("pointercancel", () => hideTips()); // the finger scrolls the page

/** Columns from a zero line, each with a hover text. */
function columns(box, items, { ticks = [], gap = 3, label, format = dollars, low = 0, high }) {
  const tip = document.createElement("div");
  tip.className = "tip";
  tip.hidden = true;
  box.append(tip);
  return figure(box, (s, w, h) => {
    const list = items();
    const left = ticks.length ? 44 : 0;
    const top = 22;
    const foot = 24;
    const max = high ? high(list) : Math.max(...list.map((x) => x.v));
    const min = Math.min(low, ...list.map((x) => x.v));
    const y = (v) => top + ((max - v) / (max - min)) * (h - top - foot);
    for (const t of typeof ticks === "function" ? ticks(max) : ticks) {
      if (t > max) continue;
      s.append(svg("line", { x1: left, x2: w, y1: y(t), y2: y(t), class: "axis" }), svg("text", { x: 0, y: y(t) + 4 }, dollars(t, 0)));
    }
    const step = (w - left) / list.length;
    const wide = Math.min(step - gap, 74);
    for (const [i, x] of list.entries()) {
      const cx = left + step * (i + 0.5);
      const from = y(Math.max(0, x.v));
      const tall = Math.max(Math.abs(y(x.v) - y(0)), 1);
      const r = Math.min(4, tall, wide / 2);
      const x0 = cx - wide / 2;
      const d =
        x.v >= 0
          ? `M${x0} ${from + tall}V${from + r}q0 ${-r} ${r} ${-r}h${wide - 2 * r}q${r} 0 ${r} ${r}V${from + tall}z`
          : `M${x0} ${from}v${tall - r}q0 ${r} ${r} ${r}h${wide - 2 * r}q${r} 0 ${r} ${-r}v${r - tall}z`;
      const hit = svg("rect", { x: left + step * i, y: 0, width: step, height: h, class: "hit" });
      hit.addEventListener("pointerenter", () => {
        tip.textContent = x.tip ?? format(x.v);
        tip.hidden = false;
        tip.style.left = Math.min(Math.max(cx, 60), w - 60) + "px";
        tip.style.top = from + "px";
      });
      hit.addEventListener("pointerleave", gone(tip));
      s.append(hit, svg("path", { d, class: "bar" + (x.v < 0 ? " loss" : "") + (x.quiet ? " quiet" : ""), "pointer-events": "none" }));
      if (label) label(s, x, cx, from, h, w);
    }
    s.append(svg("line", { x1: left, x2: w, y1: y(0), y2: y(0), class: "axis" }));
  });
}

function table(head, rows) {
  const t = document.createElement("table");
  const tr = (cells, tag) => {
    const r = document.createElement("tr");
    for (const c of cells) r.append(Object.assign(document.createElement(tag), { textContent: c }));
    return r;
  };
  t.append(tr(head, "th"), ...rows.map((r) => tr(r, "td")));
  return t;
}

/* Results of the replay */

const RISK = {
  calm: { hold: 250, day: 10, all: 30 },
  steady: { hold: 400, day: 20, all: 60 },
  bold: { hold: 600, day: 40, all: 120 },
};
let risk = "steady";
const day = (s) => new Date(`2026-${s}T00:00Z`).toLocaleDateString("en-GB", { day: "numeric", month: "short", timeZone: "UTC" });
const drawDays = columns($("#days"), () => results.days.map((d, i) => ({ d, v: results.risk[risk][i], tip: `${day(d)}: ${dollars(results.risk[risk][i])}` })), {
  ticks: (max) => (max > 60 ? [30, 60] : max > 40 ? [20, 40] : [10, 20, 30]),
  label: (s, x, cx, _, h, w) => {
    const i = results.days.indexOf(x.d);
    const last = i === results.days.length - 1;
    // The last label ends at the edge. One that would touch it is left out.
    if (i % 7 === 0 && (last || cx < w - 80)) s.append(svg("text", { x: last ? w : cx, y: h - 4, "text-anchor": last ? "end" : "middle" }, day(x.d)));
  },
});
function showRisk() {
  const v = [...results.risk[risk]].sort((a, b) => a - b);
  const r = RISK[risk];
  $("#risk-text").textContent = `Holds up to $${r.hold} of HXMR. Buys no more after a loss of $${r.day} within a day or $${r.all} in total, and sells and stops if the second lasts for half an hour.`;
  $("#r-mean").textContent = dollars(v.reduce((a, b) => a + b) / v.length);
  $("#r-median").textContent = dollars(v[v.length >> 1]);
  $("#r-worst").textContent = dollars(v[0]);
  $("#r-fall").textContent = dollars(results.fall[risk], 0);
  drawDays();
}
/** Lets a button show the numbers behind a figure. */
function asTable(button, box, make) {
  button.addEventListener("click", () => {
    const t = box.parentElement.querySelector("table");
    if (t) t.remove();
    else box.after(make());
    button.textContent = t ? "Show as a table" : "Hide the table";
  });
}
asTable($("#days-table"), $("#days"), () => table(["Day", "Calm", "Steady", "Bold"], results.days.map((d, i) => [day(d), ...["calm", "steady", "bold"].map((k) => dollars(results.risk[k][i]))])));
$("#risk").addEventListener("change", (e) => {
  risk = e.target.value;
  showRisk();
});
showRisk();

/* Real accounts: one dot each, on a line from loss to profit */

const signed = (x) => (x < 0 ? "\u2212" : "+") + Math.abs(x).toFixed(2) + "%";
const ROWS = [
  ["hedged", "Hedge every trade"],
  ["open", "Hedge a part or nothing"],
];
const earned = (list) => `${list.filter(([v]) => v > 0).length} of ${list.length} earned`;
const accountTip = document.createElement("div");
accountTip.className = "tip";
accountTip.hidden = true;
$("#accounts").append(accountTip);
figure($("#accounts"), (s, w, h) => {
  const r = 7;
  const [low, high] = [-1.6, 2.9];
  const [left, right] = [r + 1, w - r - 1];
  const x = (v) => left + ((Math.min(v, high + 0.25) - low) / (high + 0.25 - low)) * (right - left);
  const foot = 24;
  const tall = (h - foot) / ROWS.length;
  for (const t of [-1, 0, 1, 2]) s.append(svg("line", { x1: x(t), x2: x(t), y1: 0, y2: h - foot, class: t ? "grid" : "fair" }), svg("text", { x: x(t), y: h - 4, "text-anchor": "middle" }, t ? `${t < 0 ? "\u2212" : "+"}${Math.abs(t)}%${w < 560 ? "" : " a day"}` : "0"));
  for (const [i, [key, name]] of ROWS.entries()) {
    const list = results.accounts[key];
    const top = tall * i;
    s.append(svg("text", { x: 0, y: top + 15, class: "mine-text halo" }, name), svg("text", { x: w, y: top + 15, "text-anchor": "end", class: "halo" }, earned(list)));
    const placed = [];
    for (const [v, size, days] of list) {
      const cx = x(v);
      const mid = top + 22 + (tall - 22) / 2;
      const cy = [0, -1, 1, -2, 2].map((n) => mid + n * (r + 1.5)).find((y) => !placed.some(([a, b]) => Math.hypot(a - cx, b - y) < 2 * r + 2)) ?? mid;
      placed.push([cx, cy]);
      const dot = svg("circle", { cx, cy, r, class: "dot" + (v < 0 ? " loss" : "") });
      const hit = svg("circle", { cx, cy, r: r + 5, class: "hit" });
      hit.addEventListener("pointerenter", () => {
        accountTip.textContent = `${signed(v)} a day, account of ${dollars(size, 0)}, ${days} days`;
        accountTip.hidden = false;
        accountTip.style.left = Math.min(Math.max(cx, 130), w - 130) + "px";
        accountTip.style.top = cy - r + "px";
      });
      hit.addEventListener("pointerleave", gone(accountTip));
      s.append(hit, dot);
    }
  }
})();
asTable($("#accounts-table"), $("#accounts"), () => table(["Account", "Average size", "Days", "Profit a day"], ROWS.flatMap(([key, name]) => results.accounts[key].map(([v, size, days]) => [name, dollars(size, 0), days, signed(v)]))));

/* A notice, and what the price did after it */

const clock = (hour) => `${String(Math.floor(hour) % 24).padStart(2, "0")}:${String(Math.round((hour % 1) * 60)).padStart(2, "0")}`;
const moved = (x, digits = 1) => (x < 0 ? "\u2212" : x > 0 ? "+" : "") + Math.abs(x).toFixed(digits) + "%";
const hourOf = (i) => notice.from + i / 12; // a point every five minutes
const noticeTip = document.createElement("div");
noticeTip.className = "tip";
noticeTip.hidden = true;
$("#notice").append(noticeTip);
figure($("#notice"), (s, w, h) => {
  const [left, top, foot] = [44, 24, 24];
  const base = h - foot;
  const [low, high] = [-18.5, 1.5];
  const last = notice.monero.length - 1;
  const x = (hour) => left + ((hour - notice.from) / (hourOf(last) - notice.from)) * (w - left);
  const y = (v) => top + ((high - v) / (high - low)) * (base - top);
  for (const v of [0, -5, -10, -15]) s.append(svg("line", { x1: left, x2: w, y1: y(v), y2: y(v), class: v ? "grid" : "axis" }), svg("text", { x: 0, y: y(v) + 4 }, v ? moved(v, 0) : "0"));
  for (const hour of [8, 12, 16, 20]) s.append(svg("text", { x: x(hour), y: h - 4, "text-anchor": "middle" }, clock(hour)));
  s.append(svg("line", { x1: x(notice.at), x2: x(notice.at), y1: top - 6, y2: base, class: "fair" }), svg("text", { x: x(notice.at) + 7, y: top + 1, class: "mine-text halo" }, `KuCoin's notice, ${clock(notice.at)}${w < 560 ? "" : " UTC"}`));
  const line = (list) => list.map((v, i) => `${i ? "L" : "M"}${x(hourOf(i)).toFixed(1)} ${y(v).toFixed(1)}`).join("");
  s.append(svg("path", { d: line(notice.bitcoin), class: "other" }), svg("path", { d: line(notice.monero) }));
  s.append(svg("text", { x: w, y: y(notice.bitcoin[last]) + 20, "text-anchor": "end", class: "halo" }, "Bitcoin"), svg("text", { x: w, y: y(Math.min(...notice.monero.slice(-30))) + 20, "text-anchor": "end", class: "mine-text halo" }, "Monero"));

  const now = svg("line", { y1: top, y2: base, class: "now" }); // to be seen with the text
  const area = svg("rect", { x: left, y: 0, width: w - left, height: h, class: "hit" });
  const read = (e) => {
    const i = Math.max(0, Math.min(last, Math.round(((e.offsetX - left) / (w - left)) * last)));
    const at = x(hourOf(i));
    now.setAttribute("x1", at);
    now.setAttribute("x2", at);
    noticeTip.textContent = `${clock(hourOf(i))}: Monero ${moved(notice.monero[i])}, Bitcoin ${moved(notice.bitcoin[i])}`;
    noticeTip.hidden = false;
    noticeTip.style.left = Math.min(Math.max(at, 125), w - 125) + "px";
    noticeTip.style.top = "12px"; // above the chart, where it hides nothing
  };
  for (const kind of ["pointermove", "pointerdown"]) area.addEventListener(kind, read);
  area.addEventListener("pointerleave", gone(noticeTip));
  noticeTip.hidden = true;
  s.append(now, area);
})();
asTable($("#notice-table"), $("#notice"), () => table(["Time (UTC)", "Monero", "Bitcoin"], notice.monero.map((v, i) => [clock(hourOf(i)), moved(v), moved(notice.bitcoin[i])]).filter((_, i) => i % 12 === 0)));

/** The numbers behind bars that have no table to show, for a screen reader. */
function spoken(box, head, rows) {
  const e = document.createElement("div");
  e.className = "unseen";
  e.append(table(head, rows));
  box.after(e);
}

const short = (x) => "$" + (x >= 1000 ? x / 1000 + "k" : x);
columns($("#crowd"), () => results.crowd.map(([all, v]) => ({ all, v })), {
  gap: 14,
  label: (s, x, cx, y, h) => s.append(svg("text", { x: cx, y: y - 7, "text-anchor": "middle" }, dollars(x.v)), svg("text", { x: cx, y: h - 4, "text-anchor": "middle" }, short(x.all))),
})();
spoken($("#crowd"), ["In all bots together", "A day per $1,000"], results.crowd.map(([all, v]) => [dollars(all, 0), dollars(v)]));

const drawLadder = columns($("#ladder"), () => results.rungs.map(([edge, v]) => ({ edge, v })), {
  gap: 18,
  label: (s, x, cx, y, h, w) =>
    s.append(svg("text", { x: cx, y: y - 7, "text-anchor": "middle" }, dollars(x.v, w < 350 ? 0 : 2)), svg("text", { x: cx, y: h - 4, "text-anchor": "middle" }, innerWidth < 700 ? x.edge : `${x.edge} ${x.edge === 1 ? "swing" : "swings"}`)),
});
drawLadder();
spoken($("#ladder"), ["Distance in swings", "A day per $1,000"], results.rungs.map(([edge, v]) => [edge, dollars(v)]));

/* The live market */

const market = new Market();
const trip = $("#trip");

const drawBook = figure($("#book"), (s, w, h) => {
  const q = market.quotes();
  if (!q) {
    s.append(svg("text", { x: w / 2, y: h / 2, "text-anchor": "middle" }, market.failed ? "Hyperliquid does not answer right now." : "Reading the order book from Hyperliquid…"));
    return;
  }
  const narrow = w < 560;
  const base = h - 26;
  // Bps each way: the first orders need room for their labels, which are 96 pixels wide.
  const reach = [q.bids, q.asks].map(([first, second]) => Math.max(first.away / (1 - 104 / w), second.away * 1.12));
  const span = Math.max(60, Math.ceil(Math.max(...reach) / 20) * 20);
  const x = (px) => w / 2 + ((px / q.fair - 1) * 1e4 * (w / 2)) / span;
  const depth = {};
  for (const side of ["bids", "asks"]) depth[side] = market.depth(side).filter(([px]) => Math.abs(px / q.fair - 1) * 1e4 <= span).map(([px, sum]) => [x(px), sum]);
  const most = Math.max(20_000, depth.bids.at(-1)?.[1] ?? 0, depth.asks.at(-1)?.[1] ?? 0);
  const nice = [20e3, 50e3, 100e3, 200e3, 300e3, 500e3, 750e3, 1e6, 1.5e6, 2e6, 5e6].find((n) => n >= most) ?? most;
  const y = (v) => base - (v / nice) * (base - 34);
  for (const [side, edge, name] of [["bids", 0, "buy"], ["asks", w, "sell"]]) {
    const p = depth[side];
    if (!p.length) continue;
    let d = `M${p[0][0].toFixed(1)} ${base}`;
    for (const [px, sum] of p) d += `H${px.toFixed(1)}V${y(sum).toFixed(1)}`;
    d += `H${edge}`;
    s.append(svg("path", { d: d + `V${base}z`, class: "area-" + name }), svg("path", { d, class: "line-" + name }));
    const all = p.at(-1)[1];
    const sum = all < 1000 ? dollars(all, 0) : all < 1e6 ? `$${Math.round(all / 1000)}k` : `$${(all / 1e6).toFixed(1)}M`;
    s.append(svg("text", { x: edge, y: 13, "text-anchor": edge ? "end" : "start" }, sum + (w < 310 ? "" : (narrow ? " to " : " wait to ") + name)));
  }
  s.append(svg("line", { x1: 0, x2: w, y1: base, y2: base, class: "axis" }), svg("line", { x1: w / 2, x2: w / 2, y1: 22, y2: base + 5, class: "fair" }));
  s.append(svg("text", { x: w / 2, y: 13, "text-anchor": "middle", class: "mine-text" }, `Fair price ${price(q.fair)}`));
  const mark = [25, 50, 100, 200, 500, 1000].find((n) => n >= span / 3) ?? 2000;
  for (let b = mark; b < span * 0.95; b += mark) {
    const [below, above] = narrow ? [`\u2212${b / 100}%`, `+${b / 100}%`] : [`${b / 100}% below`, `${b / 100}% above`];
    s.append(svg("text", { x: w / 2 - (b / span) * (w / 2), y: h - 5, "text-anchor": "middle" }, below), svg("text", { x: w / 2 + (b / span) * (w / 2), y: h - 5, "text-anchor": "middle" }, above));
  }

  const [buy, sell] = [q.bids[0], q.asks[0]];
  const aside = Math.max(0, 100 - x(sell.px) + x(buy.px)) / 2; // so that their labels do not touch
  const stand = (o, side, first) => {
    const px = x(o.px);
    s.append(svg("line", { x1: px, x2: px, y1: base, y2: base - (first ? 58 : 34), class: "stand " + side }));
    if (first) s.append(svg("text", { x: side === "buy" ? Math.max(49, px - aside) : Math.min(w - 49, px + aside), y: base - 68, "text-anchor": "middle", class: "mine-text halo" }, `${side}s at ${price(o.px)}`));
  };
  for (const [i, o] of q.bids.entries()) stand(o, "buy", !i);
  for (const [i, o] of q.asks.entries()) stand(o, "sell", !i);

  // The round trip: a fill on each side, the hedge, and what is left between them.
  const cy = base - (narrow ? 104 : 112);
  const rings = (px, side, from) => {
    const g = svg("g", { "data-from": from });
    for (const [r, sw] of narrow ? [[17, 2.5], [10.5, 3], [4.5, 3]] : [[24, 3], [15, 3.5], [6.5, 4]]) g.append(svg("circle", { cx: px, cy, r, "stroke-width": sw, class: "ring " + side }));
    return g;
  };
  const near = Math.min(w / 2 - x(buy.px), x(sell.px) - w / 2);
  const at = narrow || near < 120 ? 46 : cy; // the sum stands between the fills if there is room
  const left = svg("g", { "data-from": 4 }, svg("rect", { x: w / 2 - 66, y: at - 14, width: 132, height: 28, class: "plate" }), svg("text", { x: w / 2, y: at + 5, "text-anchor": "middle", class: "mine-text" }, `${dollars(q.net)} is left`));
  if (at === cy) left.prepend(svg("line", { x1: x(buy.px) + 34, x2: w / 2 - 78, y1: cy, y2: cy, class: "axis" }), svg("line", { x1: w / 2 + 78, x2: x(sell.px) - 34, y1: cy, y2: cy, class: "axis" }));
  const hedge = svg("g", { "data-from": 3 }, svg("text", { x: x(buy.px), y: cy - (narrow ? 27 : 36), "text-anchor": "middle", class: "mine-text halo" }, "hedged"));
  s.append(rings(x(buy.px), "buy", 2), hedge, rings(x(sell.px), "sell", 4), left);
});

function showQuotes() {
  const q = market.quotes();
  if (!q) return;
  const sure = q.half > 0;
  $("#t-fair").textContent = dollars(q.fair);
  $("#t-half").textContent = sure ? percent(q.bids[0].away) : "…";
  $("#t-buy").textContent = dollars(q.bids[0].px);
  $("#t-sell").textContent = dollars(q.asks[0].px);
  $("#t-net").textContent = dollars(q.net);
  $("#t-fees").textContent = dollars(q.fees);
  live("#live-bid", dollars(q.bids[0].px), `${percent(q.bids[0].away)} below the fair price`);
  live("#live-premium", (q.premium < 0 ? "\u2212" : "+") + percent(q.premium), `usually ${market.slow < 0 ? "\u2212" : "+"}${percent(market.slow)}`);
}

function live(where, text, small) {
  const e = $(where);
  if (e.dataset.text === text + small) return;
  e.dataset.text = text + small;
  e.textContent = text;
  if (small) e.append(Object.assign(document.createElement("small"), { textContent: small }));
}

function showTrade() {
  const t = market.trades.at(-1);
  if (!t) return;
  const s = Math.max(0, Math.round((Date.now() - t.time) / 1000));
  const ago = s < 2 ? "just now" : s < 90 ? `${s} seconds ago` : `${Math.round(s / 60)} minutes ago`;
  live("#live-trade", `${t.sz.toFixed(2)} HXMR ${t.side === "buy" ? "bought" : "sold"} at ${price(t.px)}`, ago);
}

let seen = false; // the figure is on the screen
new IntersectionObserver(([e]) => {
  seen = e.isIntersecting;
  market.deep = seen;
  if (seen) drawBook();
}).observe($("#book"));

setInterval(() => {
  if (document.hidden) return;
  showTrade();
  showQuotes();
  if (market.volume) live("#live-volume", "$" + (market.volume / 1e6).toFixed(1) + "M");
  if (seen) {
    drawBook();
    const age = Math.round((Date.now() - market.bookAt) / 1000);
    $("#book-age").textContent = market.bookAt ? (age < 8 ? "Live from Hyperliquid" : `${age} seconds old`) : "";
  }
}, 1000);

/* The steps play once when they come into view; a click takes over */

let playing;
const steps = $$(".steps button");
function step(n) {
  trip.dataset.step = n;
  for (const b of steps) b.toggleAttribute("aria-current", b.dataset.step === String(n));
  for (const b of steps) if (b.hasAttribute("aria-current")) b.setAttribute("aria-current", "step");
}
for (const b of steps) {
  b.addEventListener("click", () => {
    clearInterval(playing);
    step(b.dataset.step);
  });
}
const play = new IntersectionObserver(
  ([e]) => {
    if (!e.isIntersecting) return;
    play.disconnect();
    if (still.matches) return step(4);
    let n = 1;
    playing = setInterval(() => {
      step(++n);
      if (n === 4) clearInterval(playing);
    }, 3200);
  },
  { threshold: 0.7 },
);
play.observe($("#book"));

/* The ink: every trade drops some */

const canvas = $("#ink");
const ink = new Marble(canvas);
const where = () => {
  const { width: w, height: h } = ink;
  if (w < 700) return { x: w * Math.random(), y: h * (0.2 + 0.55 * Math.random()) };
  const from = $(".lead").getBoundingClientRect().right + 90; // clear of the text
  return { x: from + (w - from) * Math.random(), y: h * (0.08 + 0.84 * Math.random()) };
};
let poured = false;
async function begin(list) {
  if (poured) return;
  poured = true;
  await pour(ink, list, where, { every: 60 });
}
market.addEventListener("trades", (e) => {
  if (!poured) {
    begin(e.detail);
    return;
  }
  if (document.hidden) return;
  for (const t of e.detail) ink.drop({ ...where(), size: dropSize(t.usd, ink.width) * 1.15, side: t.side, rings: lines(t.usd) });
});
setTimeout(() => {
  if (poured) return;
  begin(old.map((v) => ({ usd: Math.abs(v), side: v > 0 ? "buy" : "sell" })));
  $("#ink-note").textContent = "Each ring is a real HXMR trade of 23 December 2026. Drag to comb the ink.";
}, 5000);

let last = null;
canvas.addEventListener("pointerdown", (e) => {
  last = e;
  canvas.setPointerCapture(e.pointerId);
});
canvas.addEventListener("pointermove", (e) => {
  if (!last || e.pointerId !== last.pointerId) return;
  const box = canvas.getBoundingClientRect();
  ink.comb(e.clientX - box.left, e.clientY - box.top, (e.clientX - last.clientX) * 0.8, (e.clientY - last.clientY) * 0.8);
  last = e;
});
for (const t of ["pointerup", "pointercancel"]) canvas.addEventListener(t, () => (last = null));

market.start();
