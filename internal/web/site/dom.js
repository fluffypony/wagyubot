// The few helpers that building a page by hand needs. Text always goes in as text,
// never as HTML: much of it comes from outside.

export const $ = (id) => document.getElementById(id);

function fill(el, attrs, kids) {
  for (const [key, value] of Object.entries(attrs || {})) {
    if (value === undefined || value === null || value === false) continue;
    if (key.startsWith("on")) el.addEventListener(key.slice(2), value);
    else el.setAttribute(key, value === true ? "" : value);
  }
  el.append(...kids.flat(Infinity).filter((k) => k !== null && k !== undefined && k !== false && k !== ""));
  return el;
}

/** An HTML element: h("p", {class: "x"}, "text", child) */
export const h = (tag, attrs, ...kids) => fill(document.createElement(tag), attrs, kids);

/** The same in SVG. */
export const svg = (tag, attrs, ...kids) => fill(document.createElementNS("http://www.w3.org/2000/svg", tag), attrs, kids);

/** Sets text only when it differs, so that nothing is laid out or read out for nothing. */
export function text(el, value) {
  if (el.textContent !== value) el.textContent = value;
}

/**
 * Says whether what a part of the page shows has changed. A part is built again only
 * then, so that buttons keep their focus and an idle page costs nothing.
 */
const shown = new Map();
export function changed(part, value) {
  const key = JSON.stringify(value);
  if (shown.get(part) === key) return false;
  shown.set(part, key);
  return true;
}

const ICONS = {
  alert: "M12 3.5 22 20.5H2zM12 10v4.5M12 17.4v.1",
  info: "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM12 11v5.5M12 7.6v.1",
  check: "M4.5 12.5 9.5 17.5 19.5 7",
  cross: "M6 6l12 12M18 6 6 18",
  pause: "M9 5.5v13M15 5.5v13",
};

/** A line icon. It never stands alone: a word goes with it. */
export const icon = (name) =>
  svg("svg", { viewBox: "0 0 24 24", class: "icon", "aria-hidden": "true" }, svg("path", { d: ICONS[name] }));
