// The only three settings, and the AI agent.
import { $, h, text, changed } from "./dom.js";
import { post } from "./api.js";
import { round, signed, span, date, money } from "./format.js";
import { ask, run, toast } from "./dialog.js";
import { RISK, RISK_NAMES, NEWS, MIN_BUDGET, MAX_BUDGET } from "./rules.js";
import { send } from "./hero.js";

export function settings() {
  const form = $("controls");
  const budget = $("budget");
  let now; // what the bot uses
  // Only what the user changed in this tab, shown over the newest settings, so that
  // nothing here puts back a value that another tab or a terminal has changed.
  let draft = {};
  let live = false;

  $("risk").append(...Object.keys(RISK).map((k) => choice("risk", k, RISK_NAMES[k])));
  $("news").append(...Object.entries(NEWS).map(([k, [name, words]]) => choice("news", k, name, words)));

  const current = () => ({ ...now, ...draft });
  const differs = () => Object.keys(draft).length > 0;
  // What the bot has come to hold is no change of ours any longer.
  function prune() {
    for (const key of Object.keys(draft)) if (draft[key] === now[key]) delete draft[key];
  }
  const problem = (c) => (c.budget >= MIN_BUDGET && c.budget <= MAX_BUDGET ? "" : `The budget must be between ${round(MIN_BUDGET)} and ${round(MAX_BUDGET)}.`);

  // What each risk means in dollars at the chosen budget.
  function meanings(amount) {
    for (const [key, share] of Object.entries(RISK)) {
      const el = form.querySelector(`#risk-${key}-words`);
      const b = problem({ budget: amount }) ? now.budget : amount;
      text(el, `Up to ${round(share.cap * b)} in HXMR. Loss limit ${round(share.day * b)} a day, ${round(share.total * b)} in total.`);
    }
  }

  function paint(keepTyping) {
    const c = current();
    if (!keepTyping) budget.value = String(c.budget);
    for (const name of ["risk", "news"]) form.elements[name].value = c[name];
    form.elements.calls.checked = c.calls;
    meanings(c.budget);
    $("apply").hidden = !differs();
    text($("budget-note"), problem(c) || `From ${round(MIN_BUDGET)} to ${round(MAX_BUDGET)}.`);
    budget.setAttribute("aria-invalid", problem(c) ? "true" : "false");
    if (differs()) text($("apply-note"), live ? "Not applied yet. These change how your real money trades." : "Not applied yet.");
  }

  function edit(change, keepTyping) {
    Object.assign(draft, change);
    prune();
    paint(keepTyping);
  }

  const stepBy = (way) => {
    const b = current().budget || now.budget;
    const size = (v) => (v < 1000 ? 100 : v < 5000 ? 250 : 1000);
    const step = size(way > 0 ? b : b - 1);
    const next = way > 0 ? Math.floor(b / step) * step + step : Math.ceil(b / step) * step - step;
    edit({ budget: Math.min(MAX_BUDGET, Math.max(MIN_BUDGET, next)) });
  };
  $("less").addEventListener("click", () => stepBy(-1));
  $("more").addEventListener("click", () => stepBy(1));
  budget.addEventListener("input", () => edit({ budget: budget.valueAsNumber || 0 }, true));
  form.addEventListener("change", (e) => {
    if (e.target.type === "radio") edit({ [e.target.name]: e.target.value });
    if (e.target.type === "checkbox") edit({ [e.target.name]: e.target.checked });
  });
  $("undo").addEventListener("click", () => {
    draft = {};
    paint();
  });
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    if (!differs()) return;
    if (problem(current())) return budget.focus();
    const wanted = { ...draft };
    run(e.submitter, async () => {
      let state;
      try {
        state = await post("/api/set", { ...now, ...wanted, confirm: false });
      } catch (error) {
        if (!error.confirm) throw error;
        const yes = await ask("Allow more risk with real money?", `This change allows ${error.confirm}.`, [["yes", "Apply with real money", "primary"]]);
        if (!yes) return;
        state = await post("/api/set", { ...now, ...wanted, confirm: true });
      }
      draft = {};
      send(state);
      paint();
      toast("Settings applied.");
    });
  });

  $("to-paper").addEventListener("click", (e) =>
    run(e.target, async () => {
      const yes = await ask("Go back to paper money?", "The bot stops trading your money and deletes its key. It refuses while it can still sell what the account holds.", [["yes", "Back to paper money", "primary"]]);
      if (!yes) return;
      let state;
      try {
        state = await post("/api/live/paper", { confirm: false });
      } catch (error) {
        if (!error.confirm) throw error;
        // Something would stay that the bot cannot sell.
        const leave = await ask("Leave the account as it is?", error.message, [["yes", "Leave it and go back to paper money", "primary"]]);
        if (!leave) return;
        state = await post("/api/live/paper", { confirm: true });
      }
      send(state);
      toast("Back on paper money.");
    }),
  );

  const harness = $("harness");
  harness.addEventListener("change", () =>
    run(harness, async () => {
      send(await post("/api/agent", { harness: harness.value }));
      toast("Saved.");
    }),
  );

  return (state) => {
    live = state.mode === "live";
    $("paper-back").hidden = !live;
    const c = state.controls;
    if (changed("controls", [c, live])) {
      now = c;
      prune();
      paint(document.activeElement === budget && "budget" in draft);
    }
    missing(state);
    agent(state.agent, harness, state.time);
    helpers(state);
  };
}

// What keeps the user's account from being called, while the setting is on.
function missing(state) {
  const lines = state.controls.calls ? state.calls.missing : [];
  if (!changed("calls-missing", lines)) return;
  const el = $("calls-missing");
  el.hidden = !lines.length;
  el.replaceChildren(...lines.map((l) => h("li", null, l)));
}

function choice(name, value, label, words) {
  return h("label", { class: "choice" },
    h("input", { type: "radio", name, value, "aria-describedby": `${name}-${value}-words` }),
    h("span", null, h("strong", null, label), h("span", { id: `${name}-${value}-words`, class: "words" }, words)));
}

function agent(a, harness, time) {
  if (changed("harness", [a.can, a.wakes])) {
    harness.replaceChildren(
      h("option", { value: "" }, a.can.length ? "Do not start an agent" : "No agent found on this computer"),
      ...a.can.map((x) => h("option", { value: x.id }, `Start ${x.name}`)));
    harness.value = a.wakes;
    harness.disabled = !a.can.length;
  }
  let words = "No agent has looked at the bot yet. To connect yours, run wagyubot setup in a terminal.";
  if (a.seen) {
    const times = a.calls === 1 ? "once" : `${a.calls} times`;
    words = `${a.name || "An agent"} looked at the bot ${times} in the last 24 hours, the last time ${span(time - a.seen)} ago. `;
    words += a.held ? `It held the bot back for ${a.held} of the ${a.heldMax} minutes a day that it may.` : "It has not held the bot back today.";
  }
  text($("agent-did"), words);
}

function helpers(state) {
  const x = state.helpers;
  const days = x.since ? (state.time - x.since) / 86400000 : 0;
  const rows = [x.with.toFixed(2), x.alone.toFixed(2), x.since, Math.floor(days)];
  if (!changed("helpers", rows)) return;
  const worth = Math.abs(x.worth) < 0.005 ? "No difference so far." : `${x.worth > 0 ? "They added" : "They cost"} ${money(Math.abs(x.worth))} so far.`;
  $("helpers").replaceChildren(
    h("dl", { class: "rows" },
      h("div", null, h("dt", null, "Paper account with them"), h("dd", null, signed(x.with))),
      h("div", null, h("dt", null, "Paper account without them"), h("dd", null, signed(x.alone)))),
    h("p", { class: "quiet" }, `${worth} ${x.since ? `Measured since ${date(x.since)}. ` : ""}${days < 30 ? "It takes weeks of data before this says anything." : "One rare event can change this figure."}`),
  );
}
