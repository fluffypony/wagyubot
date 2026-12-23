// What the two charts share: clean steps for an axis, a tooltip and a table view.
import { h } from "./dom.js";

/** Round values from low to high, about count of them. */
export function ticks(low, high, count) {
  const raw = (high - low) / count;
  const mag = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].find((s) => s * mag >= raw) * mag;
  const out = [];
  for (let v = Math.ceil(low / step) * step; v <= high + step / 1e6; v += step) out.push(Math.abs(v) < step / 1e6 ? 0 : v);
  return out;
}

export function tooltip(host) {
  const box = h("div", { class: "tip", hidden: true });
  host.append(box);
  return {
    /** rows are [value, name, key class]; values lead. */
    show(x, y, title, rows) {
      box.replaceChildren(
        h("p", null, title),
        ...rows.map(([value, name, key]) => h("p", null, key && h("span", { class: `line-key ${key}` }), h("strong", null, value), " ", name)),
      );
      box.hidden = false;
      const left = x + 14 + box.offsetWidth > host.clientWidth ? x - 14 - box.offsetWidth : x + 14;
      box.style.transform = `translate(${Math.max(0, left)}px, ${Math.max(0, y)}px)`;
    },
    hide: () => (box.hidden = true),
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
