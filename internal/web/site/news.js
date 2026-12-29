// The news on the price of Monero, and what the rule and the agent expect of it.
import { $, h, svg, changed, text } from "./dom.js";
import { get } from "./api.js";
import { money, change, when } from "./format.js";
import { ticks, axes, tooltip, textSize } from "./chart.js";

const HEIGHT = 220;
const HOURS = { day: 24, week: 168, month: 720 };
const WEIGHTS = ["Noise", "Worth knowing", "Serious", "Critical"];
const TIERS = ["", "official", "press", "rumour"];
const RUMOUR = 3;
const SHOWN = 5; // reports of one event: a story that many carry must not fill the list
const HOUR = 3600e3;

// What Monero did an hour and a day after an item, or has done so far.
const moves = (n, now) => [[n.hour, HOUR, "in 1 h"], [n.day, 24 * HOUR, "in 24 h"]].filter(([move]) => move !== undefined)
  .map(([move, after, name]) => [change(move), now - n.time < after ? "so far" : name]);

const mark = (weight) => h("span", { class: "mark-box" }, h("span", { class: `mark w${weight}` }));

// The reports of one event are told together. An official one speaks for it before the
// press and a rumour, and of those the earliest. It is as grave as two publishers make
// it, and before that as the gravest of those who could. A rumour is neither, unless
// there is nothing else.
function events(items) {
  const groups = new Map();
  for (const n of items) {
    const key = n.event || n.id;
    groups.set(key, [...(groups.get(key) || []), n]);
  }
  return [...groups.values()].map((reports) => {
    reports.sort((a, b) => a.tier - b.tier || a.time - b.time);
    const [lead] = reports;
    const counted = lead.tier < RUMOUR ? reports.filter((r) => r.tier < RUMOUR) : reports;
    const from = reports.length > 1 ? [...new Set(counted.map((r) => r.publisher || r.source))].join(", ") : lead.source;
    return { ...lead, weight: lead.grade || Math.max(...counted.map((r) => r.weight)), from, reports };
  });
}

const outlet = (n) => `${n.source}, ${TIERS[n.tier]}`;
const dated = (n) => `${n.undated ? "first seen " : ""}${when(n.time)}`;

// What is said of the reports that are not listed.
function others(reports) {
  const left = reports.slice(SHOWN);
  if (!left.length) return null;
  const rumours = left.filter((r) => r.tier >= RUMOUR).length;
  const which = !rumours ? "" : rumours === left.length ? ", from rumours" : `, ${rumours} of them rumours`;
  return h("span", { class: "also" }, h("span", { class: "sub" }, `And ${left.length} more report${left.length > 1 ? "s" : ""}${which}.`));
}
const title = (n) => (/^https:\/\//.test(n.url) ? h("a", { href: n.url, target: "_blank", rel: "noopener noreferrer" }, n.title) : n.title);

export function news() {
  const host = $("news-chart");
  const list = $("news-list");
  const more = $("news-more");
  const plot = h("div", { class: "plot" });
  const legend = h("p", { class: "legend" });
  host.append(plot, legend);
  let off = () => {}; // ends the reading
  const tip = tooltip(plot, () => off());

  let span = "week";
  let level = 1;
  let rows = 6; // how many the list shows
  let items = [];
  let prices = [];
  let last; // the newest state
  let asked = 0;
  let loaded = "";
  let hovered = false; // a pointer is on the chart
  let reading = null; // what is being read off the chart: the ID of an item, or a time

  async function load() {
    asked = Date.now();
    const want = `${span} ${level}`;
    const [n, p] = await Promise.all([get(`/api/news?hours=${HOURS[span]}&weight=${level}&n=300`), get(`/api/prices?hours=${HOURS[span]}`)]);
    if (want !== `${span} ${level}`) return;
    // The bot also finds old items when it looks at a source for the first time.
    // One without a time stands where the bot first saw it, and says so.
    const timed = n.map((x) => (x.time ? x : { ...x, time: x.seen, undated: true }));
    [items, prices, loaded] = [timed.filter((x) => x.time >= last.time - HOURS[span] * HOUR).sort((a, b) => b.time - a.time), p, want];
    fill();
    if (!hovered) draw();
  }

  function fill() {
    // A link that somebody is on stays theirs when the list is built again.
    const on = list.contains(document.activeElement) && document.activeElement.getAttribute("href");
    const all = events(items); // the last heard of first
    more.hidden = all.length <= rows;
    const { now, last: over } = last.forecasts;
    if (!changed("news", [all.slice(0, rows), now.length, over.length, last.controls.news])) return;
    if (!items.length) {
      const none = `No ${level ? "important " : ""}news in the last ${span === "day" ? "24 hours" : HOURS[span] / 24 + " days"}.`;
      list.replaceChildren(h("p", { class: "empty" }, last.controls.news === "off" ? "Reaction to news is off, so the bot reads none." : none));
      return;
    }
    const head = ["News", "Monero after it", "The bot", "The agent"];
    list.replaceChildren(h("table", { class: "records news", role: "table" },
      h("thead", { role: "rowgroup" }, h("tr", { role: "row" }, head.map((t) => h("th", { scope: "col", role: "columnheader" }, t)))),
      h("tbody", { role: "rowgroup" }, all.slice(0, rows).map((n) => {
        const expected = [...now, ...over].filter((f) => n.reports.some((r) => r.id === f.news)).map((f) => [f.who, `${now.includes(f) ? "Expects" : "Expected"} Monero to ${f.side > 0 ? "rise" : "fall"}`]);
        const by = (who) => expected.filter(([w]) => w === who).map(([, words]) => h("span", { class: "sub" }, words));
        const verdicts = n.reports.filter((r) => r.verdict);
        return h("tr", { role: "row" }, [
          [title(n),
            h("span", { class: "sub" }, mark(n.weight), `${WEIGHTS[n.weight]} · ${n.reports.length > 1 ? n.from : outlet(n)} · ${dated(n)}`),
            n.reports.slice(1, SHOWN).map((r) => h("span", { class: "also" }, title(r), h("span", { class: "sub" }, `${outlet(r)} · ${dated(r)}`))),
            others(n.reports)],
          h("span", null, moves(n, last.time).map(([move, name]) => h("span", { class: "move" }, h("strong", null, move), ` ${name}`))),
          h("span", null, n.status || n.did, by("rule")),
          h("span", null, verdicts.map((r) => [h("span", null, r.verdict[0].toUpperCase() + r.verdict.slice(1)), r.note && h("span", { class: "sub" }, r.note)]), by("agent")),
        ].map((c, i) => h("td", { role: "cell", "data-label": head[i] }, c)));
      }))));
    if (on) list.querySelector(`a[href="${CSS.escape(on)}"]`)?.focus({ preventScroll: true });
  }

  function draw() {
    host.hidden = prices.length < 2;
    const width = host.clientWidth; // 0 when it is hidden
    // The new chart takes over from the old one: the focus, and what is being read.
    const focused = plot.contains(document.activeElement);
    const place = reading;
    tip.hide();
    plot.querySelector("svg")?.remove();
    hovered = false;
    reading = null;
    if (!width) return;
    const points = last.market.xmr ? [...prices, [last.time, last.market.xmr]] : prices;
    const [t0, t1] = [points[0][0], points.at(-1)[0]];
    const all = points.map((p) => p[1]);
    const room = Math.max((Math.max(...all) - Math.min(...all)) * 0.1, all[0] * 0.002);
    const [low, high] = [Math.min(...all) - room, Math.max(...all) + room];
    const [left, right, top, bottom] = [56, 8, 10, 26];
    const x = (t) => left + ((t - t0) / (t1 - t0)) * (width - left - right);
    const y = (v) => top + ((high - v) / (high - low)) * (HEIGHT - top - bottom);
    const nearest = (t) => points.reduce((best, p) => (Math.abs(p[0] - t) < Math.abs(best[0] - t) ? p : best));

    const { now, last: over } = last.forecasts;
    const spans = [...over, ...now].filter((f) => f.from && f.ends > t0);
    const bands = spans.map((f) => {
      const from = x(Math.max(f.opens, t0));
      const wide = x(Math.min(f.ends, t1)) - from;
      return svg("g", { class: f.side > 0 ? "buy" : "sell" },
        svg("rect", { class: "fill", x: from, y: top, width: Math.max(wide, 1), height: HEIGHT - top - bottom }),
        // where the line is not, when it goes as expected
        wide > 110 * textSize() && svg("text", { class: "expects", x: from + 8, y: f.side > 0 ? top + 16 : HEIGHT - bottom - 8 }, expects(f)));
    });
    // The most serious ones lie on top.
    const marks = events(items).filter((n) => n.time >= t0).sort((a, b) => a.time - b.time);
    const dots = new Map(marks.map((n) => [n, svg("circle", { class: `mark w${n.weight}`, cx: x(n.time), cy: y(nearest(n.time)[1]), r: [3.5, 4.5, 6, 7.5][n.weight] })]));
    const cross = svg("g", { class: "cross", visibility: "hidden" }, svg("line", { y1: top, y2: HEIGHT - bottom }), svg("circle", { class: "own", r: 4 }));
    const chart = svg("svg", { width, height: HEIGHT, role: "img", tabindex: 0,
      "aria-label": `The price of Monero from ${when(t0)} to ${when(t1)}, now ${money(all.at(-1))}, with ${marks.length} news items. Use the arrow keys to go from one to the next.` },
      bands,
      axes({ marks: ticks(low, high, 3), x, y, t0, t1, left, right, width, height: HEIGHT }),
      svg("path", { class: "own", d: points.map((p, i) => `${i ? "L" : "M"}${x(p[0]).toFixed(1)} ${y(p[1]).toFixed(1)}`).join("") }),
      cross,
      [...dots].sort(([a], [b]) => a.weight - b.weight).map(([, dot]) => dot));
    plot.append(chart);
    const kinds = [3, 2, 1, 0].filter((w) => marks.some((n) => n.weight === w));
    legend.replaceChildren(...kinds.map((w) => h("span", null, mark(w), WEIGHTS[w])));

    let at = marks.length; // the item that is being read
    off = () => {
      reading = null;
      cross.setAttribute("visibility", "hidden");
      for (const dot of dots.values()) dot.classList.remove("on");
      tip.hide();
    };
    function item(i) {
      off();
      at = Math.max(0, Math.min(marks.length - 1, i));
      const n = marks[at];
      reading = n.id;
      dots.get(n).classList.add("on");
      tip.show(x(n.time), top, `${dated(n)} · ${n.from}`, [[n.title, ""], ...moves(n, last.time)], y(nearest(n.time)[1]));
    }
    function price(t) {
      off();
      const p = nearest(t);
      reading = p[0];
      const [line, dot] = cross.children;
      for (const end of ["x1", "x2"]) line.setAttribute(end, x(p[0]));
      dot.setAttribute("cx", x(p[0]));
      dot.setAttribute("cy", y(p[1]));
      cross.setAttribute("visibility", "visible");
      tip.show(x(p[0]), top, when(p[0]), [[money(p[1]), "a Monero"], ...spans.filter((f) => f.opens <= p[0] && p[0] <= f.ends).map((f) => [expects(f), f.who === "rule" ? "by the rule" : "by the agent"])], y(p[1]));
    }
    function read(e) {
      hovered = true;
      const near = marks.map((n, i) => [Math.hypot(x(n.time) - e.offsetX, (y(nearest(n.time)[1]) - e.offsetY) / 3), i]).sort((a, b) => a[0] - b[0])[0];
      if (near && near[0] < 14) item(near[1]);
      else price(t0 + ((e.offsetX - left) / (width - left - right)) * (t1 - t0));
    }
    chart.addEventListener("pointermove", read);
    chart.addEventListener("pointerdown", read);
    chart.addEventListener("pointerleave", (e) => {
      if (e.pointerType !== "touch") off();
      draw(); // what came in the meantime
    });
    chart.addEventListener("pointercancel", () => off()); // the finger scrolls the page
    chart.addEventListener("blur", () => chart.isConnected && off());
    chart.addEventListener("keydown", (e) => {
      const way = { ArrowLeft: -1, ArrowRight: 1, Home: -marks.length, End: marks.length }[e.key];
      if (!way || !marks.length) return;
      e.preventDefault();
      item(at + way);
      tip.say();
    });
    if (focused) chart.focus({ preventScroll: true });
    const same = marks.findIndex((n) => n.id === place);
    if (same >= 0) item(same);
    else if (typeof place === "number") price(place);
  }

  function reload() {
    const want = `${span} ${level}`;
    load().catch((error) => {
      // What is there already stays; the next try comes within a minute.
      if (want !== `${span} ${level}` || want === loaded) return;
      [items, prices, loaded] = [[], [], ""];
      draw();
      changed("news", null);
      more.hidden = true;
      list.replaceChildren(h("p", { class: "empty" }, error.message));
    });
  }
  $("news-span").addEventListener("change", (e) => {
    [span, rows, hovered] = [e.target.value, 6, false];
    reload();
  });
  $("news-level").addEventListener("change", (e) => {
    [level, rows, hovered] = [Number(e.target.value), 6, false];
    reload();
  });
  more.addEventListener("click", () => {
    rows += 12;
    fill();
  });
  let width = 0;
  new ResizeObserver(() => {
    if (host.parentElement.clientWidth === width) return;
    width = host.parentElement.clientWidth;
    if (loaded) draw();
  }).observe(host.parentElement);

  let seen = "";
  return (state) => {
    // A forecast is about hours, so begin with the day when there is one.
    if (!last && state.forecasts.now.length) {
      span = "day";
      $("news-span").querySelector("[value=day]").checked = true;
    }
    last = state;
    forecasts(state);
    const silent = state.silent.map((s) => s.source);
    $("news-silent").hidden = !silent.length;
    text($("news-silent"), `No answer from ${new Intl.ListFormat("en-GB").format(silent)}, so what is reported there is missing here.`);
    // News arrive without a line in the journal, so look again now and then.
    const key = `${state.latest} ${state.controls.news} ${state.market.ready}`;
    if (key === seen && Date.now() - asked < 60000) return;
    seen = key;
    reload();
  };
}

const expects = (f) => `Expected to ${f.side > 0 ? "rise" : "fall"}`;
const MAKERS = { rule: "the bot's rule for removals", agent: "your AI agent" };

function forecasts(state) {
  const { now, rule, agent } = state.forecasts;
  const shown = now.map((f) => [f.who, f.side, f.why, f.opens, f.ends, f.from, change(f.gain)]);
  const off = state.controls.news === "off";
  if (!changed("forecasts", [shown, rule, agent, off])) return;
  $("forecasts").replaceChildren(now.length ? h("ul", { class: "limits" }, now.map((f) => {
    const does = `Monero ${f.side > 0 ? "rises" : "falls"}`;
    return h("li", null,
      h("div", null,
        h("h3", null, f.from ? `${does}, until ${when(f.ends)}` : `${does}, from ${when(f.opens)} on`),
        h("p", null, f.why),
        h("p", { class: "quiet" }, f.from ? `By ${MAKERS[f.who]}, since ${when(f.opens)} at ${money(f.from)}` : `By ${MAKERS[f.who]}, which waits because such falls begin late`)),
      f.from ? h("p", { class: "gain" }, h("strong", null, change(f.gain)), h("span", { class: "quiet" }, "after costs")) : null);
  })) : h("p", { class: "quiet" }, `None now. ${off ? "Reaction to news is off, so the bot makes none" : "The bot makes one when an exchange removes Monero"}, and your AI agent can make its own.`));
  const worth = (r) => (r.n ? `${r.right} of ${r.n} right, ${change(r.mean)} each${r.skill ? ", more than luck" : ""}` : "None finished yet");
  $("forecasters").replaceChildren(...[["An exchange removes Monero", rule], ["Your AI agent", agent]].map(([name, r]) => h("div", null, h("dt", null, name), h("dd", null, worth(r)))));
  text($("forecast-note"), rule.n || agent.n ? `Play money, after funding and 0.15% for costs.${rule.skill || agent.skill ? "" : " So far, this can be luck."}` : "Each one is scored with play money against the real price.");
}
