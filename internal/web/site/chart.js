// What the charts share: clean steps for an axis, a tooltip and a table view.
import { h, svg } from "./dom.js";
import { clock, date } from "./format.js";

/** How much larger the user reads than usual. */
export const textSize = () => parseFloat(getComputedStyle(document.documentElement).fontSize) / 16;

/** Round values from low to high, about count of them. */
export function ticks(low, high, count) {
  const raw = (high - low) / count;
  const mag = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].find((s) => s * mag >= raw) * mag;
  const out = [];
  for (let v = Math.ceil(low / step) * step; v <= high + step / 1e6; v += step) out.push(Math.abs(v) < step / 1e6 ? 0 : v);
  return out;
}

/** The lines and names of an axis of dollars and one of time. */
export function axes({ marks, x, y, t0, t1, left, right, width, height }) {
  const step = marks[1] - marks[0];
  const long = t1 - t0 > 2 * 86400000;
  const size = textSize();
  return [
    marks.map((v) => [
      svg("line", { class: v === 0 ? "zero" : "grid", x1: left, x2: width - right, y1: y(v), y2: y(v) }),
      svg("text", { class: "tick", x: left - 8, y: y(v) + 4, "text-anchor": "end" }, axis(v, step)),
    ]),
    stamps(t0, t1, Math.max(2, Math.min(6, Math.floor((width - left - right) / (72 * size))))).map((t) => {
      // A label near an end of the axis stays inside it.
      const anchor = x(t) < left + 24 * size ? "start" : x(t) > width - right - 24 * size ? "end" : "middle";
      return svg("text", { class: "tick", x: x(t), y: height - 6, "text-anchor": anchor }, long ? date(t) : clock(t));
    }),
  ];
}

// Where the time axis is named: over several days at midnights, so that no date comes
// twice, over some hours at whole ones, and else at even distances.
function stamps(t0, t1, most) {
  const hours = (t1 - t0) / 3600000;
  if (hours < 3) return Array.from({ length: most }, (_, i) => t0 + ((t1 - t0) * i) / (most - 1));
  const out = [];
  const at = new Date(t0);
  if (hours <= 48) {
    const step = [1, 2, 3, 6, 12].find((h) => Math.floor(hours / h) <= most) || 24;
    for (at.setMinutes(60, 0, 0); at.getTime() <= t1; at.setHours(at.getHours() + 1)) if (at.getHours() % step === 0) out.push(at.getTime());
    return out;
  }
  for (at.setHours(24, 0, 0, 0); at.getTime() <= t1; at.setDate(at.getDate() + 1)) out.push(at.getTime());
  const every = Math.ceil(out.length / most);
  return out.filter((_, i) => i % every === 0);
}

function axis(v, step) {
  if (v === 0) return "$0";
  const digits = step < 1 ? 2 : Number.isInteger(step) ? 0 : 1;
  return (v < 0 ? "\u2212$" : "$") + Math.abs(v).toLocaleString("en-US", { minimumFractionDigits: digits, maximumFractionDigits: digits });
}

/**
 * A box that says what somebody reads off a chart. A finger covers the chart, so what it
 * showed stays when it lifts. away ends it when somebody touches something else.
 */
export function tooltip(host, away) {
  const box = h("div", { class: "tip", hidden: true });
  const heard = h("p", { class: "sr", "aria-live": "polite" });
  host.append(box, heard);
  document.addEventListener("pointerdown", (e) => box.hidden || host.contains(e.target) || away());
  return {
    /** rows are [value, name, key class]; values lead. The box stands beside the point at x, dot. */
    show(x, y, title, rows, dot) {
      box.replaceChildren(
        h("p", null, title),
        ...rows.map(([value, name, key]) => h("p", null, key && h("span", { class: `line-key ${key}` }), h("strong", null, value), " ", name)),
      );
      box.hidden = false;
      const right = x + 14 + box.offsetWidth <= host.clientWidth;
      const left = x - 14 - box.offsetWidth;
      // With no room on either side it would lie on the point, so it goes under it.
      if (!right && left < 0 && dot < y + box.offsetHeight + 10) y = dot + 14;
      box.style.transform = `translate(${right ? x + 14 : Math.max(0, left)}px, ${Math.max(0, y)}px)`;
    },
    hide: () => (box.hidden = true),
    /** Reads the box out, for those who went there with the keyboard and may not see it. */
    say: () => (heard.textContent = [...box.children].map((p) => p.textContent.trim()).join(", ")),
  };
}

/** The same numbers as a table, for those who cannot or will not read the chart. */
export function table(caption, head, rows) {
  return h("table", null,
    h("caption", { class: "sr" }, caption),
    h("thead", null, h("tr", null, head.map((t) => h("th", { scope: "col" }, t)))),
    h("tbody", null, rows.map((r) => h("tr", null, r.map((c, i) => h(i ? "td" : "th", i ? null : { scope: "row" }, c))))),
  );
}

export function tableView(label) {
  const body = h("div", { class: "scroll" });
  const view = h("details", { class: "table-view" }, h("summary", null, label), body);
  return { view, body };
}
