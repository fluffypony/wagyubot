import { WIDTH, F, chart, closeup, overview, account, left, dollars, clock } from "/try/chart.js";

const $ = (s) => document.querySelector(s);
const still = matchMedia("(prefers-reduced-motion: reduce)");

const MARK = Date.UTC(2026, 10, 26) / 1000; // the day that is shown
const EVERY = 15; // seconds between two frames of the replay
const FRAMES = 86_400 / EVERY;
const SPAN = 5400; // what the close-up of the replay shows, s
const SECONDS = 20; // how long the day takes to play

// The fall takes five minutes of the day, so the day slows down around it.
const FALL_FROM = MARK + 14 * 3600 + 55 * 60;
const FALL_TO = MARK + 15 * 3600 + 25 * 60;
const pace = [0];
for (let i = 0; i < FRAMES; i++) {
  const t = MARK + (i + 1) * EVERY;
  pace.push(pace[i] + (t > FALL_FROM && t <= FALL_TO ? 10 : 1));
}

const signed = (x) => (x > 0.005 ? "+" : "") + dollars(Math.abs(x) < 0.005 ? 0 : x);
const set = (where, text) => {
  const e = $(where);
  if (e.textContent !== text) e.textContent = text;
};
const settings = () => ({ budget: +$("#setup [name=budget]:checked").value, risk: $("#setup [name=risk]:checked").value });
const holds = { calm: 0.25, steady: 0.4, bold: 0.6 };

const NAMES = {
  data: "Market data",
  broken: "Price without meaning",
  discount: "HXMR far below Monero",
  premium: "HXMR far above Monero",
  venues: "Exchanges disagree",
  fast: "Monero moved fast",
  day: "Loss limit for a day",
  drawdown: "Loss limit in total",
  loss: "Large loss for half an hour",
  margin: "Little margin left",
  liquidation: "Hedge near a forced close",
  hedge: "Hedge not done",
  hot: "Large payouts by Wagyu",
  bridge: "Wagyu's bridge",
  status: "Wagyu's status",
  issuer: "Wagyu's reserve moved",
  flee: "Wagyu's reserve is being sold",
  signers: "Keys of the reserve changed",
};
const nameOf = (key) => NAMES[key] ?? key;
// The program has a button that clears this rule.
const textOf = (e) => e.text + (e.key === "drawdown" ? " This page has no button for that." : "");

function line(e) {
  if (e.k === "on") return [`${nameOf(e.key)}. ${textOf(e)}`, "rule"];
  if (e.k === "off") return [`${nameOf(e.key)}: over.`, "rule over"];
  const coins = e.sz.toLocaleString("en-US", { maximumFractionDigits: e.coin === "XMR" ? 3 : 2 });
  if (e.coin === "XMR") return [e.side < 0 ? `Hedged: sold ${coins} XMR short at ${dollars(e.px)}` : `Bought back ${coins} XMR of the hedge at ${dollars(e.px)}`, "hedge"];
  return [`${e.side > 0 ? "Bought" : "Sold"} ${coins} HXMR at ${dollars(e.px)}`, e.side > 0 ? "bought" : "sold"];
}

const item = (tag, text, cls) => Object.assign(document.createElement(tag), { textContent: text, className: cls ?? "" });

/** Brings the rules in force up to date with what happened next. */
function follow(rules, events) {
  for (const e of events) {
    if (e.k === "on") rules.set(e.key, e);
    else if (e.k === "off") rules.delete(e.key);
  }
  return rules;
}

/** Fills the list of rules in force and the log, unless they show this state already. */
function lists(rulesBox, logBox, state, inForce, events, seek) {
  if (logBox.dataset.state === state) return;
  logBox.dataset.state = state;

  const rules = [...inForce().values()].map((e) => {
    const li = document.createElement("li");
    li.append(item("b", nameOf(e.key)), ` since ${clock(e.t)}. ${textOf(e)}`);
    return li;
  });
  rulesBox.replaceChildren(...(rules.length ? rules : [item("li", "None.", "empty")]));

  const rows = [];
  for (const e of events.slice(-200).reverse()) {
    const [text, cls] = line(e);
    const li = item("li", "", cls);
    const when = item("time", clock(e.t));
    if (seek) {
      const b = item("button", "");
      b.type = "button";
      b.append(when, " ", text);
      b.addEventListener("click", () => seek(e.t));
      li.append(b);
    } else li.append(when, " ", text);
    rows.push(li);
  }
  logBox.replaceChildren(...(rows.length ? rows : [item("li", "Nothing yet.", "empty")]));
}

/** What the bot offers now, or why it offers nothing. */
function orders(frame, side) {
  const list = [0, 1, 2].map((i) => frame[(side === "bids" ? F.bids : F.asks) + i]).filter((p) => p > 0);
  if (list.length) return { n: list.length, first: list[0], text: `${list.length} at ${list.map((p) => dollars(p)).join(", ")}` };
  const flags = frame[F.flags];
  let why = "";
  if (flags & 4) why = side === "bids" ? "it is selling and stopping" : "it sells at once instead";
  else if (flags & 2) why = "a safety rule stops all quotes";
  else if (side === "bids" && flags & 1) why = "a safety rule says buy no more";
  else if (side === "bids" && flags & 16) why = "it holds as much HXMR as it may";
  else if (flags & 8) why = "no distance pays right now";
  else if (side === "asks" && frame[F.held] < 10) why = "it holds no HXMR to sell";
  return { n: 0, why, text: why ? `None: ${why}.` : "None." };
}

/* The replay */

const runs = new Map(); // by budget and risk
let run; // the one that is shown
let started = false;
let worker;
let wanted = 0; // the number of the newest request
let position = 0; // how far the day has played, in units of pace
let playing = false;
let failed = false;
let saidEnd;
const view = { id: "replay" };

/** The frame at the playhead, -1 before the first. */
function frameAt() {
  let lo = 0;
  let hi = FRAMES;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (pace[mid] <= position + 1e-9) lo = mid;
    else hi = mid - 1;
  }
  return Math.min(lo, run ? run.count : 0) - 1;
}

const drawClose = chart($("#closeup"), (s, w, h) => {
  if (!run) return;
  closeup(s, w, h, { frames: run.frames, end: frameAt(), events: run.events, span: SPAN, start: MARK, every: (w) => (w < 480 ? 1800 : 900), view, smooth: playing && !still.matches });
});
const drawOverview = chart($("#overview"), (s, w, h) => overview(s, w, h, { frames: run?.frames, count: run?.count ?? 0, total: FRAMES, end: frameAt(), span: SPAN, start: MARK }));
const drawAccount = chart($("#account"), (s, w, h) => account(s, w, h, { frames: run?.frames, count: run?.count ?? 0, total: FRAMES, end: frameAt(), start: MARK, base: run?.summary?.start ?? 0 }));

function draw() {
  const end = frameAt();
  const t = end < 0 ? MARK : run.frames[end * WIDTH + F.t];
  const frame = end < 0 ? null : run.frames.subarray(end * WIDTH, (end + 1) * WIDTH);
  const over = run?.done && end === FRAMES - 1;
  const start = run?.summary?.start;

  const shown = t - MARK >= 86_400 ? "24:00" : clock(t);
  set("#clock", shown);
  const seek = $("#seek");
  seek.value = Math.round((t - MARK) / 60);
  seek.setAttribute("aria-valuetext", frame ? `${shown} UTC, HXMR ${dollars(frame[F.last])}, account ${dollars(frame[F.value])}` : "00:00 UTC");

  set("#f-fall", frame ? dollars(frame[F.fall]) : "–");
  set("#f-fall-at", frame && frame[F.fall] >= 0.005 ? `at ${clock(frame[F.fallAt])}, ${((100 * frame[F.fall]) / run.budget).toFixed(1)}% of the budget` : "\u00a0");
  set("#f-value", frame ? dollars(frame[F.value]) : start ? dollars(start) : "–");
  set("#f-value-note", start ? `${dollars(start)} at midnight` : "\u00a0");
  set("#f-result", over ? signed(run.summary.profit) : "–");
  set("#f-result-note", over ? `${run.summary.fills} trades and hedges` : "at the end of the day");
  set("#f-held", frame ? dollars(frame[F.held]) : "–");
  set("#f-held-note", run ? `buys no more at ${dollars(run.budget * holds[run.risk], 0)}` : "\u00a0");

  set("#now-bids", frame ? orders(frame, "bids").text : "–");
  set("#now-asks", frame ? orders(frame, "asks").text : "–");
  const events = run?.events ?? [];
  let n = 0;
  while (frame && n < events.length && events[n].t <= t) n++;
  const past = events.slice(0, n);
  lists($("#rules"), $("#log"), `${run?.key} ${n}`, () => follow(new Map(), past), past, goTo);

  set("#play", playing ? "Pause" : over ? "Play again" : "Play");
  drawClose();
  drawOverview();
  drawAccount();

  if (over && saidEnd !== run.key) {
    saidEnd = run.key;
    set("#announce", `End of the day with ${dollars(run.budget, 0)} and ${run.risk}: largest fall ${dollars(run.summary.fall)} at ${clock(run.summary.fallAt)}, result ${signed(run.summary.profit)}.`);
  }
  status();
}

function status() {
  if (failed || !started) return;
  let text;
  if (!run.count) text = run.at ? `Warming up on 25 November, which is not counted: ${Math.round((100 * (run.at - run.from)) / (run.mark - run.from))}%` : "Loading the bot and the recorded day…";
  else if (playing) text = run.done || pace[run.count] > position ? "26 November, playing. It slows down for the fall." : "The bot is still trading this part of the day…";
  else text = frameAt() === FRAMES - 1 ? "The end of the day." : "Paused.";
  set("#status", text);
}

let scheduled = false;
const redraw = () => {
  if (scheduled) return;
  scheduled = true;
  requestAnimationFrame(() => {
    scheduled = false;
    draw();
  });
};

let before = 0;
function tick(now) {
  if (!playing) return;
  // A tab that was away goes on where it was.
  const dt = Math.min(now - before, 100) / 1000;
  before = now;
  // Never beyond what the bot has computed, and never back: after other settings the
  // playhead waits where it is until the bot has got that far.
  const most = pace[run.count];
  position = Math.max(position, Math.min(position + (dt * pace[FRAMES]) / SECONDS, most));
  if (run.done && position >= most) playing = false;
  draw();
  if (playing) requestAnimationFrame(tick);
}
function play(on) {
  if (on === playing) return redraw();
  playing = on;
  if (on) {
    before = performance.now();
    requestAnimationFrame(tick);
  }
  redraw();
}

/** Puts the playhead on the frame that ends at time t, and stops there. A frame that
 * is not computed yet shows as soon as it is. */
function goTo(t) {
  if (!run) return;
  run.autoplay = false;
  play(false);
  const frames = Math.min(FRAMES, Math.max(0, Math.ceil((t - MARK) / EVERY)));
  position = pace[frames];
  redraw();
}

function fail(text) {
  failed = true;
  playing = false;
  worker?.terminate();
  worker = undefined;
  if (run && !run.done) runs.delete(run.key);
  set("#status", text);
  set("#announce", text);
  $("#retry").hidden = false;
  set("#play", "Play");
}

function replayWorker() {
  if (worker) return worker;
  worker = new Worker("/try/worker.js");
  worker.onerror = (e) => {
    e.preventDefault();
    fail("The bot could not be loaded. Check the connection and try again.");
  };
  worker.onmessage = ({ data: m }) => {
    if (m.type === "error") return fail(m.what === "load" ? "The bot could not be loaded. Check the connection and that your browser has WebAssembly." : "The recorded day could not be loaded. Check the connection and try again.");
    if (m.type !== "chunk" || m.id !== wanted || !run) return;
    run.frames.set(m.frames, run.count * WIDTH);
    run.count += m.frames.length / WIDTH;
    run.events.push(...m.events);
    run.events.sort((a, b) => a.t - b.t);
    Object.assign(run, { at: m.at, from: m.from, mark: m.mark, done: m.done });
    if (run.count) run.summary = m.summary;
    for (const b of ["#seek", "#to-fall", "#to-end", "#play", "#table-button"]) $(b).disabled = !run.count;
    if (run.done) ready();
    // With less motion nothing plays by itself: it shows the fall, and waits.
    if (run.autoplay && still.matches && run.count * EVERY + MARK >= FALL_TO) goTo(MARK + 15 * 3600 + 12 * 60);
    redraw();
  };
  return worker;
}

function ready() {
  set("#announce", `The replay is ready. Largest fall ${dollars(run.summary.fall)} at ${clock(run.summary.fallAt)} UTC.`);
  table(false);
}

/** Shows the run of the chosen settings, and has it computed if it is new. */
function choose() {
  const { budget, risk } = settings();
  const key = `${budget} ${risk}`;
  failed = false;
  $("#retry").hidden = true;
  if (run && run.key !== key && !run.done) runs.delete(run.key); // its computing stops here
  run = runs.get(key);
  if (!run || (!run.done && !worker)) {
    run = { key, budget, risk, frames: new Float64Array(FRAMES * WIDTH), count: 0, events: [], done: false };
    runs.set(key, run);
    replayWorker().postMessage({ type: "replay", id: ++wanted, budget, risk });
    for (const b of ["#seek", "#to-fall", "#to-end", "#play", "#table-button"]) $(b).disabled = true;
  } else {
    wanted++;
    for (const b of ["#seek", "#to-fall", "#to-end", "#play", "#table-button"]) $(b).disabled = false;
    if (run.done) ready();
  }
  table(false);
  redraw();
}

function start() {
  started = true;
  play(false);
  position = 0;
  choose();
  $("#start").textContent = "Start over";
  // The day is below the button: bring it into view.
  if ($("#closeup").getBoundingClientRect().bottom > innerHeight) $(".transport").scrollIntoView({ block: "start", behavior: still.matches ? "auto" : "smooth" });
  if (still.matches) {
    run.autoplay = !run.done;
    if (run.done) goTo(MARK + 15 * 3600 + 12 * 60);
  } else play(true);
}

$("#setup").addEventListener("submit", (e) => {
  e.preventDefault();
  start();
});
// The bot is fetched when the visitor is about to start, not with the page.
for (const kind of ["pointerenter", "focus", "touchstart"]) $("#start").addEventListener(kind, replayWorker, { once: true, passive: true });
$("#setup").addEventListener("change", () => started && choose());
$("#retry").addEventListener("click", () => (run && started ? (choose(), still.matches || play(true)) : start()));
$("#play").addEventListener("click", () => {
  if (!playing && frameAt() === FRAMES - 1) position = 0;
  play(!playing);
});
$("#to-fall").addEventListener("click", () => goTo(MARK + 15 * 3600 + 12 * 60));
$("#to-end").addEventListener("click", () => goTo(MARK + 86_400));
$("#seek").addEventListener("input", (e) => goTo(MARK + e.target.value * 60));

// A finger or a mouse on the day's charts moves in time. A finger may also be about to
// scroll the page, so it must move sideways first, or tap.
for (const box of [$("#overview"), $("#account")]) {
  let down; // where a finger went down that has not moved sideways yet
  const move = (e) => {
    const rect = box.getBoundingClientRect();
    goTo(MARK + Math.max(0, Math.min(1, (e.clientX - rect.left - left()) / (rect.width - left()))) * 86_400);
  };
  const take = (e) => {
    down = undefined;
    box.setPointerCapture(e.pointerId);
    move(e);
  };
  box.addEventListener("pointerdown", (e) => {
    if (!run?.count) return;
    if (e.pointerType === "touch") down = e.isPrimary ? e.clientX : undefined;
    else take(e);
  });
  box.addEventListener("pointermove", (e) => {
    if (box.hasPointerCapture(e.pointerId)) move(e);
    else if (down !== undefined && Math.abs(e.clientX - down) > 8) take(e);
  });
  box.addEventListener("pointerup", (e) => {
    if (down !== undefined) move(e);
    down = undefined;
  });
  box.addEventListener("pointercancel", () => (down = undefined)); // it scrolls
}

/** The numbers behind the charts, hour by hour. */
function table(toggle = true) {
  const box = $("#table");
  const shown = box.firstChild !== null;
  if (toggle ? shown : !shown) {
    box.replaceChildren();
  } else if (run?.count) {
    const t = document.createElement("table");
    const row = (cells, tag) => {
      const tr = document.createElement("tr");
      tr.append(...cells.map((c) => item(tag, c)));
      t.append(tr);
    };
    row(["Time (UTC)", "Monero", "HXMR", "HXMR held", "Since midnight"], "th");
    for (let i = 3600 / EVERY - 1; i < run.count; i += 3600 / EVERY) {
      const at = (f) => run.frames[i * WIDTH + f];
      row([i === FRAMES - 1 ? "24:00" : clock(at(F.t)), dollars(at(F.xmr)), dollars(at(F.last)), dollars(at(F.held)), signed(at(F.value) - run.summary.start)], "td");
    }
    box.replaceChildren(t);
  }
  set("#table-button", box.firstChild ? "Hide the table" : "Show the day as a table");
}
$("#table-button").addEventListener("click", () => table(true));

/* Live prices, on paper */

const LIVE = 600; // seconds that the live chart shows
let liveWorker;
let live; // {frames, count, events, heard, rules, budget, risk, fills, problem}
const liveView = { id: "live" };

const drawLive = chart($("#live-chart"), (s, w, h) => {
  if (!live?.count) {
    return;
  }
  const end = live.count - 1;
  closeup(s, w, h, { frames: live.frames, end, events: live.events, span: LIVE, start: live.frames[F.t], every: (w) => (w < 480 ? 300 : 120), view: liveView, smooth: !still.matches });
});

function showLive() {
  const frame = live.count ? live.frames.subarray((live.count - 1) * WIDTH, live.count * WIDTH) : null;
  let text = "Loading the bot and the last two days of prices…";
  if (frame) text = live.problem ? `Not quoting: ${live.problem}.` : `Quoting on live prices with ${dollars(live.budget, 0)} of play money and the ${live.risk} setting.`;
  set("#live-status", text);
  set("#l-value", frame ? dollars(frame[F.value]) : "–");
  set("#l-value-note", `started with ${dollars(live.budget, 0)}`);
  set("#l-fills", String(live.fills ?? 0));
  for (const side of ["bids", "asks"]) {
    const o = frame && orders(frame, side);
    set(`#l-${side}`, o?.n ? dollars(o.first) : "–");
    set(`#l-${side}-note`, o ? (o.n ? `${side === "bids" ? "highest" : "lowest"} of ${o.n}` : o.why || "none") : "\u00a0");
  }
  lists($("#live-rules"), $("#live-log"), `${live.id} ${live.heard}`, () => live.rules, live.events);
  drawLive();
}

function stopLive(text) {
  liveWorker?.terminate();
  liveWorker = undefined;
  set("#live-start", "Quote on live prices");
  set("#live-status", text);
}

let lives = 0;
function startLive() {
  stopLive("");
  const { budget, risk } = settings();
  live = { id: ++lives, frames: new Float64Array(LIVE * WIDTH), count: 0, events: [], heard: 0, rules: new Map(), budget, risk };
  liveWorker = new Worker("/try/worker.js");
  const gone = "The bot could not be loaded. Check the connection and that your browser has WebAssembly, then try again.";
  liveWorker.onerror = (e) => {
    e.preventDefault();
    stopLive(gone);
  };
  liveWorker.onmessage = ({ data: m }) => {
    if (m.type === "error") return stopLive(m.what === "exchange" ? "Hyperliquid does not answer right now. Try again in a minute." : gone);
    if (m.type === "live") {
      const n = m.frames.length / WIDTH;
      if (n) {
        const drop = Math.max(0, live.count + n - LIVE);
        live.frames.copyWithin(0, drop * WIDTH, live.count * WIDTH);
        live.count -= drop;
        live.frames.set(m.frames, live.count * WIDTH);
        live.count += n;
      }
      follow(live.rules, m.events);
      live.heard += m.events.length;
      live.events = [...live.events, ...m.events].slice(-500);
      Object.assign(live, { problem: m.problem, fills: m.fills });
    }
    showLive();
  };
  liveWorker.postMessage({ type: "live", budget, risk });
  $("#live-view").hidden = false;
  set("#live-start", "Stop");
  showLive();
}
$("#live-start").addEventListener("click", () => (liveWorker ? stopLive("Stopped. The paper account is gone.") : startLive()));

redraw();
