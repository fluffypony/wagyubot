// The charts of the page, drawn from the frames of the bot. A frame is WIDTH numbers:
// the same as in cmd/web/sim.go.
export const WIDTH = 16;
export const F = { t: 0, xmr: 1, last: 2, low: 3, high: 4, bids: 5, asks: 8, value: 11, held: 12, fall: 13, fallAt: 14, flags: 15 };
export const PAUSED = 2;

export const dollars = (x, digits = 2) => (x < 0 ? "\u2212$" : "$") + Math.abs(x).toLocaleString("en-US", { minimumFractionDigits: digits, maximumFractionDigits: digits });
export const clock = (t) => new Date(t * 1000).toISOString().slice(11, 16);

// The charts' words grow with the visitor's text size, and so does the room for them.
let size = 1;
const grown = (px) => px * size;
/** The room for the prices at the left of a chart, px. */
export const left = () => grown(46);

function svg(tag, attrs = {}, text) {
  const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  if (text !== undefined) e.textContent = text;
  return e;
}

/** Keeps a box's drawing up to date: draw is called with a fresh SVG of its size. */
export function chart(box, draw) {
  const render = () => {
    const w = box.clientWidth;
    const h = box.clientHeight;
    if (!w) return;
    size = parseFloat(getComputedStyle(document.documentElement).fontSize) / 16;
    const s = svg("svg", { viewBox: `0 0 ${w} ${h}` });
    draw(s, w, h);
    box.querySelector("svg")?.remove();
    box.append(s);
  };
  new ResizeObserver(render).observe(box);
  return render;
}

const nice = (span, many) => {
  const raw = span / many;
  const ten = 10 ** Math.floor(Math.log10(raw));
  return [1, 2, 5, 10].map((n) => n * ten).find((n) => n >= raw);
};

/** A line through points, broken where y is not a number. */
function path(n, x, y) {
  let d = "";
  let pen = "M";
  for (let i = 0; i < n; i++) {
    const v = y(i);
    if (Number.isNaN(v)) {
      pen = "M";
      continue;
    }
    d += `${pen}${x(i).toFixed(1)} ${v.toFixed(1)}`;
    pen = "L";
  }
  return d;
}

/** The same for orders, which rest at a price until they move. */
function steps(n, x, y) {
  let d = "";
  let on = false;
  for (let i = 0; i < n; i++) {
    const v = y(i);
    if (Number.isNaN(v)) {
      on = false;
      continue;
    }
    d += on ? `H${x(i).toFixed(1)}V${v.toFixed(1)}` : `M${x(i - 1).toFixed(1)} ${v.toFixed(1)}H${x(i).toFixed(1)}`;
    on = true;
  }
  return d;
}

/**
 * The prices, orders and trades of the span that ends at frame end. view holds the
 * price range between two drawings, so that it moves smoothly while the day plays.
 */
export function closeup(s, w, h, { frames, end, events, span, start, every, view, smooth }) {
  const [side, right, top, foot, up, half] = [left(), 8, 10, grown(22), grown(4), grown(18)];
  const t = end >= 0 ? frames[end * WIDTH + F.t] : start;
  const t1 = Math.max(t, start + span);
  const t0 = t1 - span;
  const x = (at) => side + ((at - t0) / span) * (w - side - right);
  let first = end;
  while (first > 0 && frames[(first - 1) * WIDTH + F.t] >= t0) first--;
  const n = end < 0 ? 0 : end - first + 1;
  const at = (i, f) => frames[(first + i) * WIDTH + f];

  let low = Infinity;
  let high = -Infinity;
  for (let i = 0; i < n; i++) {
    for (let f = F.xmr; f < F.value; f++) {
      const v = at(i, f);
      if (v > 0) {
        low = Math.min(low, v);
        high = Math.max(high, v);
      }
    }
  }
  if (low > high) return;
  const pad = Math.max((high - low) * 0.08, high * 0.001);
  [low, high] = [low - pad, high + pad];
  if (smooth && view.low !== undefined) {
    view.low += (low - view.low) * 0.2;
    view.high += (high - view.high) * 0.2;
  } else [view.low, view.high] = [low, high];
  [low, high] = [view.low, view.high];
  const y = (v) => top + ((high - v) / (high - low)) * (h - top - foot);

  const step = nice(high - low, Math.max(2, Math.floor((h - top - foot) / grown(52))));
  for (let v = Math.ceil(low / step) * step; v < high; v += step) {
    s.append(svg("line", { x1: side, x2: w - right, y1: y(v), y2: y(v), class: "grid" }), svg("text", { x: 0, y: y(v) + up }, dollars(v, step < 1 ? 2 : 0)));
  }
  const tick = every(w);
  for (let v = Math.ceil(t0 / tick) * tick; v <= t1; v += tick) {
    if (x(v) < w - right - half) s.append(svg("text", { x: Math.max(x(v), side + half), y: h - up, "text-anchor": "middle" }, clock(v)));
  }

  const clip = svg("clipPath", { id: "clip-" + view.id });
  clip.append(svg("rect", { x: side, y: 0, width: w - side - right, height: h - foot }));
  const g = svg("g", { "clip-path": `url(#clip-${view.id})` });
  s.append(clip, g);

  // Where the bot has no orders at all.
  let quiet = -1;
  for (let i = 0; i <= n; i++) {
    const on = i < n && at(i, F.flags) & PAUSED;
    if (on && quiet < 0) quiet = i;
    if (!on && quiet >= 0) {
      const from = x(quiet ? at(quiet - 1, F.t) : at(0, F.t));
      g.append(svg("rect", { x: from, y: top, width: Math.max(x(at(i - 1, F.t)) - from, 1), height: h - top - foot, class: "quiet" }));
      quiet = -1;
    }
  }

  const tx = (i) => x(i < 0 ? at(0, F.t) - (n > 1 ? at(1, F.t) - at(0, F.t) : 0) : at(i, F.t));
  const price = (f) => (i) => (at(i, f) > 0 ? y(at(i, f)) : NaN);
  g.append(svg("path", { d: path(n, tx, price(F.xmr)), class: "line xmr" }));
  // HXMR trades only now and then, so it is no line: a mark where it traded, as tall as
  // the prices of that moment.
  let traded = "";
  for (let i = 0; i < n; i++) {
    if (at(i, F.low) > 0) traded += `M${tx(i).toFixed(1)} ${y(at(i, F.low)).toFixed(1)}V${y(at(i, F.high)).toFixed(1)}`;
  }
  g.append(svg("path", { d: traded, class: "traded" }));
  for (const [f, kind] of [[F.bids, "bids"], [F.asks, "asks"]]) {
    for (let level = 2; level >= 0; level--) g.append(svg("path", { d: steps(n, tx, price(f + level)), class: `order ${kind}` + (level ? " far" : "") }));
  }
  for (const e of events) {
    if (e.k !== "fill" || e.coin === "XMR" || e.t < t0 || e.t > t) continue;
    g.append(svg("circle", { cx: x(e.t), cy: y(e.px), r: 5, class: e.side > 0 ? "fill bids" : "fill asks" }));
  }
}

/** One column per pixel of the day: the lowest, highest and last of each value. */
function columns(n, total, w, low, high, last) {
  const out = [];
  for (let i = 0; i < n; i++) {
    const c = Math.floor((i / total) * w);
    const o = (out[c] ??= { c, low: Infinity, high: -Infinity, last: NaN });
    o.low = Math.min(o.low, low(i));
    o.high = Math.max(o.high, high(i));
    o.last = last(i);
  }
  return out.filter(Boolean);
}

/** The whole day's prices, with the part that the close-up shows. */
export function overview(s, w, h, { frames, count, total, end, span, start }) {
  const [side, top, foot, up] = [left(), 6, grown(20), grown(4)];
  const x = (at) => side + ((at - start) / 86_400) * (w - side);
  for (const hour of [6, 12, 18]) s.append(svg("line", { x1: x(start + hour * 3600), x2: x(start + hour * 3600), y1: top, y2: h - foot, class: "grid" }), svg("text", { x: x(start + hour * 3600), y: h - up, "text-anchor": "middle" }, clock(hour * 3600)));
  s.append(svg("line", { x1: side, x2: w, y1: h - foot, y2: h - foot, class: "axis" }));
  if (count < 2) return;
  const v = (i, f) => frames[i * WIDTH + f];
  let low = Infinity;
  let high = -Infinity;
  for (let i = 0; i < count; i++) {
    // Where nobody traded, low and high are not numbers, and no comparison holds.
    for (const f of [F.xmr, F.low, F.high]) {
      if (v(i, f) < low) low = v(i, f);
      if (v(i, f) > high) high = v(i, f);
    }
  }
  const y = (p) => top + ((high - p) / (high - low)) * (h - top - foot - 4);
  s.append(svg("text", { x: 0, y: y(high) + grown(10) }, dollars(high, 0)), svg("text", { x: 0, y: y(low) }, dollars(low, 0)));
  const wide = Math.floor(w - side);
  const hx = columns(count, total, wide, (i) => v(i, F.low) || Infinity, (i) => v(i, F.high) || -Infinity, (i) => v(i, F.last));
  const xm = columns(count, total, wide, (i) => v(i, F.xmr), (i) => v(i, F.xmr), (i) => v(i, F.xmr));
  const cx = (list) => (i) => side + list[i].c + 0.5;
  s.append(svg("path", { d: path(xm.length, cx(xm), (i) => y(xm[i].last)), class: "line xmr" }));
  const range = hx.filter((c) => c.low <= c.high);
  s.append(svg("path", { d: path(range.length, cx(range), (i) => y(range[i].high)) + range.map((c) => `L${side + c.c + 0.5} ${y(c.low).toFixed(1)}`).reverse().join("") + "z", class: "range" }));
  s.append(svg("path", { d: path(hx.length, cx(hx), (i) => (hx[i].last > 0 ? y(hx[i].last) : NaN)), class: "line hxmr" }));
  if (end >= 0) {
    const t = v(end, F.t);
    const from = x(Math.max(start, t - span));
    s.append(svg("rect", { x: from, y: top, width: Math.max(x(Math.max(t, start + span)) - from, 2), height: h - top - foot, class: "window" }));
    s.append(svg("line", { x1: x(t), x2: x(t), y1: top - 4, y2: h - foot, class: "playhead" }));
  }
}

/** What the account gained or lost up to frame end, and its largest fall. */
export function account(s, w, h, { frames, count, total, end, start, base }) {
  const [side, top, foot, up] = [left(), 18, grown(20), grown(4)];
  const x = (at) => side + ((at - start) / 86_400) * (w - side);
  for (const hour of [6, 12, 18]) s.append(svg("line", { x1: x(start + hour * 3600), x2: x(start + hour * 3600), y1: top, y2: h - foot, class: "grid" }), svg("text", { x: x(start + hour * 3600), y: h - up, "text-anchor": "middle" }, clock(hour * 3600)));
  if (count < 2) {
    s.append(svg("line", { x1: side, x2: w, y1: h - foot, y2: h - foot, class: "axis" }));
    return;
  }
  const v = (i) => frames[i * WIDTH + F.value] - base;
  // The scale is that of the whole day, so that it stands still while the day plays.
  let low = 0;
  let high = 0;
  for (let i = 0; i < count; i++) {
    low = Math.min(low, v(i));
    high = Math.max(high, v(i));
  }
  if (high === low) high = low + 1;
  const y = (p) => top + ((high - p) / (high - low)) * (h - top - foot);
  const step = nice(high - low, 3);
  for (let p = Math.ceil(low / step) * step; p <= high; p += step) {
    s.append(svg("line", { x1: side, x2: w, y1: y(p), y2: y(p), class: Math.abs(p) < step / 2 ? "axis" : "grid" }), svg("text", { x: 0, y: y(p) + up }, dollars(p, step < 1 ? 2 : 0)));
  }
  if (end < 0) return;
  const cols = columns(end + 1, total, Math.floor(w - side), v, v, v);
  const cx = (i) => side + cols[i].c + 0.5;
  s.append(svg("path", { d: path(cols.length, cx, (i) => y(cols[i].low)) + [...cols].reverse().map((c) => `L${side + c.c + 0.5} ${y(c.high).toFixed(1)}`).join("") + "z", class: "range strong" }));
  s.append(svg("path", { d: path(cols.length, cx, (i) => y(cols[i].last)), class: "line hxmr" }));
  const fall = frames[end * WIDTH + F.fall];
  const at = frames[end * WIDTH + F.fallAt];
  if (fall >= 0.005) {
    // The fall was measured every second, the frames are 15 apart.
    const i = Math.min(count - 1, Math.max(0, Math.round((at - start) / 15) - 1));
    const bottom = v(i);
    const px = x(at);
    const [a, b] = [y(Math.min(bottom + fall, high)), y(bottom)];
    s.append(svg("path", { d: `M${px - 5} ${a}H${px + 5}M${px} ${a}V${b}M${px - 5} ${b}H${px + 5}`, class: "fall" }));
    // Beside its lower end, where the line does not stay for long.
    const rightward = px < w - grown(150);
    s.append(svg("text", { x: px + (rightward ? 9 : -9), y: b - 1, "text-anchor": rightward ? "start" : "end", class: "strong halo" }, `Fell ${dollars(fall, fall < 100 ? 2 : 0)}`));
  }
}
