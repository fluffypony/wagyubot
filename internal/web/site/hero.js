// Is it working, how much did it make, what is it doing: the top of the page, and the
// main switch in the bar.
import { $, text, h, changed } from "./dom.js";
import { post } from "./api.js";
import { money, round, signed, tone, date, when } from "./format.js";
import { ask, run } from "./dialog.js";

const PHASES = {
  starting: ["Starting", "idle"],
  trading: ["Trading", "good"],
  careful: ["Careful", "warn"],
  resting: ["Resting", "warn"],
  paused: ["Paused", "idle"],
  stopped: ["Stopped", "idle"],
  leaving: ["Selling", "warn"],
  blind: ["Cannot trade", "bad"],
};

export function hero(live) {
  let said = "";
  $("hero-note").replaceChildren();
  return (state) => {
    const m = state.money;
    const [word, kind] = PHASES[state.phase] || [state.phase, "idle"];
    text($("phase"), word);
    $("dot").className = `dot ${kind}`;
    text($("headline"), state.headline);
    // The sentence changes with the prices; only a new situation is worth hearing.
    const situation = `${state.mode} ${state.phase}`;
    if (situation !== said) {
      said = situation;
      text($("announce"), `${word}. ${state.headline}`);
    }
    figure($("profit"), m, m.profit);
    text($("profit-label"), m.known ? `${m.profit <= -0.005 ? "Loss" : "Profit"} since ${date(state.since)}, after all fees` : "Profit: not known until the bot has read the prices and the account");
    figure($("day"), m, m.day);
    figure($("week"), m, m.week);
    text($("equity"), m.known ? money(m.equity) : NONE);
    note(state, live);
  };
}

const NONE = "\u2013"; // where a zero would be wrong

function figure(el, m, value) {
  text(el, m.known ? signed(value) : NONE);
  el.classList.toggle("loss", m.known && tone(value) === "loss");
}

// What a reader should know beside the figures: play money, or a first day.
function note(state, live) {
  const m = state.money;
  let words = "";
  if (state.mode === "paper") words = "This is play money on live market data.";
  else if (state.full) words = `On the first day the bot uses ${round(m.budget)} of your ${round(state.controls.budget)}. All of it from ${when(state.full)}.`;
  else if (m.budget < 0.95 * state.controls.budget) words = `The account holds less than your budget, so the bot uses ${round(m.budget)}.`;
  const el = $("hero-note");
  el.hidden = !words;
  if (!changed("hero-note", [state.mode, words])) return;
  el.replaceChildren(h("span", null, words));
  if (state.mode === "paper") el.append(h("button", { type: "button", class: "btn", onclick: () => live.open() }, "Go live with real money"));
}

export function power() {
  const button = $("power");
  let stopped = false;
  button.addEventListener("click", () =>
    run(button, async () => {
      if (stopped) return send(await post("/api/start"));
      const how = await ask("Stop the bot?", "Its orders come down and stay down until you press Start.", [
        ["keep", "Take the orders down", "primary"],
        ["sell", "Take the orders down and sell everything"],
      ]);
      if (how) send(await post("/api/stop", { sell: how === "sell" }));
    }),
  );
  return (state) => {
    const label = $("mode");
    text(label, state.mode === "live" ? "Real money" : "Paper money");
    label.className = `mode ${state.mode}`;
    stopped = state.limits.some((l) => l.from === "you" && (l.kind === "pause" || l.kind === "sell"));
    button.hidden = false;
    text(button, stopped ? "Start" : "Stop");
    button.classList.toggle("primary", stopped);
  };
}

export const send = (state) => dispatchEvent(new CustomEvent("bot-state", { detail: state }));
