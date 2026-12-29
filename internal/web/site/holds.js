// What needs the user, and everything that holds the bot back.
import { $, h, icon, changed } from "./dom.js";
import { post } from "./api.js";
import { when } from "./format.js";
import { ask, run, toast } from "./dialog.js";
import { send } from "./hero.js";

const TITLES = { clear: "An alarm waits for you", key: "The key needs renewing", account: "Trouble with the account", disk: "Trouble with the disk", sleep: "The computer may sleep", swap: "A swap needs you", upgrade: "A new version is out", agent: "Your AI agent" };
const WHO = { rule: "A safety rule", you: "You", agent: "Your AI agent", news: "A news item" };
const DOES = { careful: "Trades carefully", no_buying: "Buys no HXMR", pause: "No orders", sell: "Sells and stops" };

export function holds(live, swaps, coins) {
  return (state) => {
    needs(state, live, swaps, coins);
    limits(state, live);
  };
}

function clearButton() {
  return h("button", {
    type: "button", class: "btn", onclick: (e) =>
      run(e.target, async () => {
        const yes = await ask("Clear the alarm?", [
          "Clear it only after you looked into what happened. The bot then trades again, and the loss limits count from this moment.",
        ], [["yes", "I checked it: clear the alarm", "primary"]]);
        if (!yes) return;
        send(await post("/api/clear"));
        toast("Alarm cleared.");
      }),
  }, "Check and clear");
}

function action(need, state, live, swaps, coins) {
  switch (need.kind) {
    case "clear":
      return clearButton();
    case "swap": {
      const kind = state.drain?.kind;
      return h("button", { type: "button", class: "btn", onclick: () => (kind ? coins.open(kind) : swaps.open()) }, kind ? "Show it" : "Show the swap");
    }
    case "key":
    case "account":
      return state.mode === "live" && h("button", { type: "button", class: "btn", onclick: () => live.renew(state.money.account) }, "Approve a new key");
    case "sleep":
      return h("button", {
        type: "button", class: "btn", onclick: (e) =>
          run(e.target, async () => {
            send(await post("/api/sleepless"));
            toast("Noted. If the computer does sleep, the bot warns you again.");
          }),
      }, "It never sleeps now");
    case "upgrade":
      return h("button", {
        type: "button", class: "btn", onclick: async () => {
          await navigator.clipboard?.writeText("wagyubot upgrade").then(() => toast("Copied. Paste it into a terminal."), () => toast("Type wagyubot upgrade in a terminal."));
        },
      }, "Copy the command");
    default:
      return null;
  }
}

function needs(state, live, swaps, coins) {
  const el = $("needs");
  el.hidden = !state.needs.length;
  if (!changed("needs", [state.needs, state.mode, state.drain?.kind])) return;
  el.replaceChildren(h("ul", null, state.needs.map((n) =>
    h("li", { class: n.kind === "upgrade" ? "need calm" : "need" },
      icon(n.kind === "upgrade" ? "info" : "alert"),
      h("div", null, h("h2", null, n.kind === "swap" && state.drain?.kind ? "Your Monero needs you" : TITLES[n.kind] || "Needs you"), h("p", null, n.text)),
      action(n, state, live, swaps, coins)))));
}

function limits(state) {
  if (!changed("limits", state.limits)) return;
  const el = $("limits");
  if (!state.limits.length) {
    el.replaceChildren(h("p", { class: "none" }, icon("check"), "Nothing holds the bot back."));
    return;
  }
  el.replaceChildren(h("ul", { class: "limits" }, state.limits.map((l) => {
    const until = l.until ? `until ${when(l.until)}` : l.stays ? "until you clear the alarm" : l.from === "you" ? "until you say otherwise" : "until the cause is gone";
    let button = null;
    if (l.stays) button = clearButton();
    else if (l.id) {
      button = h("button", {
        type: "button", class: "btn", onclick: (e) =>
          run(e.target, async () => send(await post("/api/release", { id: l.id }))),
      }, "End it now");
    }
    return h("li", null,
      h("div", null,
        h("h3", null, `${DOES[l.kind] || l.kind}, ${until}`),
        h("p", null, l.text),
        h("p", { class: "quiet" }, `${WHO[l.from] || l.from}, since ${when(l.since)}`)),
      button);
  })));
}
