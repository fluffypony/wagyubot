// Profit over time, with the paper twin that no agent and no news steer.
import { $, h, svg, changed } from "./dom.js";
import { get } from "./api.js";
import { signed, clock, date, when } from "./format.js";
import { ticks, tooltip, table, tableView } from "./chart.js";

const HEIGHT = 240;

export function history() {
  const host = $("history");
  const plot = h("div", { class: "plot" });
  const legend = h("p", { class: "legend", hidden: true },
    h("span", null, h("span", { class: "line-key own" }), "Your account"),
    h("span", null, h("span", { class: "line-key twin" }), "Without the agent and the news"));
  const empty = h("p", { class: "empty", hidden: true }, "No history yet. The bot records a point every minute, and the line starts to move with the first trade.");
  const { view, body } = tableView("Show as a table");
  host.append(legend, plot, empty, view);
  const tip = tooltip(plot);

  let points = [];
  let range = "day";
  let asked = 0;
  let loaded = false;
  let book = "";
  let reading = null; // the time that is being read off the chart
  let hovered = false; // a pointer is on the chart
  let waiting = false; // for the pointer to leave, to draw what is new

  async function load() {
    asked = Date.now();
    const want = range;
    const found = await get(`/api/history?range=${want}`);
    if (want !== range) return;
    points = found;
    loaded = true;
    if (!changed("history", [want, points])) return;
    // Not under somebody's pointer.
    if (hovered) waiting = true;
    else draw();
  }

  function draw() {
    const width = host.clientWidth; // the plot itself may still be hidden
    // A line that never left zero says nothing yet.
    const enough = points.length > 1 && points.some((p) => p.profit || p.alone);
    empty.hidden = enough;
    plot.hidden = view.hidden = !enough;
    const twin = enough && points.some((p) => Math.abs(p.profit - p.alone) >= 0.005);
    legend.hidden = !twin;
    // The new chart takes over from the old one: the focus, and the place being read.
    const old = plot.querySelector("svg");
    const focused = old && document.activeElement === old;
    const place = reading;
    tip.hide();
    old?.remove();
    reading = null;
    hovered = waiting = false;
    if (!enough || !width) return;
    const drawn = points; // the chart reads what it shows, also when newer points wait

    const all = points.flatMap((p) => (twin ? [p.profit, p.alone] : [p.profit]));
    let low = Math.min(...all);
    let high = Math.max(...all);
    // Zero is on the axis when it is near; else the day's movement would be a flat line.
    const reach = Math.max(high - low, 1);
    if (low > 0 && low < reach) low = 0;
    if (high < 0 && -high < reach) high = 0;
    if (high - low < 1) [low, high] = [low >= 0 && low < 0.5 ? 0 : low - 0.5, Math.max(high + 0.5, 1)];
    const room = (high - low) * 0.08;
    [low, high] = [low === 0 ? 0 : low - room, high === 0 ? 0 : high + room];
    const marks = ticks(low, high, 4);
    const step = marks[1] - marks[0];

    const left = 56;
    const right = 8;
    const top = 10;
    const bottom = 26;
    const t0 = points[0].time;
    const t1 = points.at(-1).time;
    const x = (t) => left + ((t - t0) / (t1 - t0)) * (width - left - right);
    const y = (v) => top + ((high - v) / (high - low)) * (HEIGHT - top - bottom);
    const path = (key) => points.map((p, i) => `${i ? "L" : "M"}${x(p.time).toFixed(1)} ${y(p[key]).toFixed(1)}`).join("");

    const long = t1 - t0 > 2 * 86400000;
    const times = stamps(t0, t1, Math.max(2, Math.min(6, Math.floor(width / 130))));
    const last = points.at(-1);
    const cross = svg("g", { class: "cross", visibility: "hidden" },
      svg("line", { y1: top, y2: HEIGHT - bottom }), svg("circle", { class: "twin", r: 4 }), svg("circle", { class: "own", r: 4 }));
    const chart = svg("svg", { width, height: HEIGHT, role: "img", tabindex: 0, "aria-label": `Profit from ${when(t0)} to ${when(t1)}, ending at ${signed(last.profit)}. Use the arrow keys to read it.` },
      marks.map((v) => [
        svg("line", { class: v === 0 ? "zero" : "grid", x1: left, x2: width - right, y1: y(v), y2: y(v) }),
        svg("text", { class: "tick", x: left - 8, y: y(v) + 4, "text-anchor": "end" }, axis(v, step)),
      ]),
      times.map((t) => {
        // A label near an end of the axis stays inside it.
        const anchor = x(t) < left + 24 ? "start" : x(t) > width - right - 24 ? "end" : "middle";
        return svg("text", { class: "tick", x: x(t), y: HEIGHT - 6, "text-anchor": anchor }, long ? date(t) : clock(t));
      }),
      twin && svg("path", { class: "twin", d: path("alone") }),
      svg("path", { class: "own", d: path("profit") }),
      svg("circle", { class: "own end", cx: x(last.time), cy: y(last.profit), r: 4 }),
      cross,
    );
    plot.append(chart);

    let at = drawn.length - 1;
    const point = (i) => {
      at = Math.max(0, Math.min(drawn.length - 1, i));
      const p = drawn[at];
      reading = p.time;
      const [line, other, own] = cross.children;
      line.setAttribute("x1", x(p.time));
      line.setAttribute("x2", x(p.time));
      own.setAttribute("cx", x(p.time));
      own.setAttribute("cy", y(p.profit));
      other.setAttribute("cx", x(p.time));
      other.setAttribute("cy", y(p.alone));
      other.style.display = twin ? "" : "none";
      cross.setAttribute("visibility", "visible");
      tip.show(x(p.time), top, when(p.time), [[signed(p.profit), "your account", "own"], ...(twin ? [[signed(p.alone), "without agent and news", "twin"]] : [])]);
    };
    const off = () => {
      reading = null;
      cross.setAttribute("visibility", "hidden");
      tip.hide();
    };
    const nearest = (t) => {
      let i = drawn.findIndex((p) => p.time >= t);
      if (i < 0) i = drawn.length - 1;
      else if (i > 0 && t - drawn[i - 1].time < drawn[i].time - t) i--;
      return i;
    };
    const read = (e) => {
      hovered = true;
      point(nearest(t0 + ((e.offsetX - left) / (width - left - right)) * (t1 - t0)));
    };
    chart.addEventListener("pointermove", read);
    chart.addEventListener("pointerdown", read);
    chart.addEventListener("pointerleave", () => {
      hovered = false;
      off();
      if (waiting) draw();
    });
    chart.addEventListener("blur", off);
    chart.addEventListener("keydown", (e) => {
      const move = { ArrowLeft: -1, ArrowRight: 1, Home: -drawn.length, End: drawn.length }[e.key];
      if (!move) return;
      e.preventDefault();
      point(at + move);
    });
    if (focused) chart.focus({ preventScroll: true });
    if (place !== null) point(nearest(place));
    if (view.open) rows(twin);
  }

  // The table is built only when somebody looks at it.
  function rows(twin) {
    const every = Math.max(1, Math.ceil(points.length / 48));
    const some = points.filter((_, i) => (points.length - 1 - i) % every === 0).reverse();
    body.replaceChildren(table("Profit over time", twin ? ["Time", "Your account", "Without agent and news"] : ["Time", "Profit"],
      some.map((p) => (twin ? [when(p.time), signed(p.profit), signed(p.alone)] : [when(p.time), signed(p.profit)]))));
  }
  view.addEventListener("toggle", () => view.open && rows(!legend.hidden));

  $("range").addEventListener("change", (e) => {
    range = e.target.value;
    hovered = false; // another span was asked for, so draw it
    load().catch(() => {});
  });
  let width = 0;
  new ResizeObserver(() => {
    if (host.clientWidth !== width) {
      width = host.clientWidth;
      if (loaded) draw();
    }
  }).observe(host);

  return (state) => {
    const key = `${state.mode} ${state.since}`;
    if (key === book && Date.now() - asked < 30000) return;
    book = key;
    load().catch(() => {});
  };
}

// Where the time axis is named. Over several days that is at midnights, so that no
// date comes twice.
function stamps(t0, t1, most) {
  if (t1 - t0 <= 2 * 86400000) return Array.from({ length: most }, (_, i) => t0 + ((t1 - t0) * i) / (most - 1));
  const midnights = [];
  const day = new Date(t0);
  for (day.setHours(24, 0, 0, 0); day.getTime() <= t1; day.setDate(day.getDate() + 1)) midnights.push(day.getTime());
  const every = Math.ceil(midnights.length / most);
  return midnights.filter((_, i) => i % every === 0);
}

function axis(v, step) {
  if (v === 0) return "$0";
  const digits = step < 1 ? 2 : Number.isInteger(step) ? 0 : 1;
  return (v < 0 ? "\u2212$" : "$") + Math.abs(v).toLocaleString("en-US", { minimumFractionDigits: digits, maximumFractionDigits: digits });
}
