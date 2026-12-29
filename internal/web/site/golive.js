// Going live, in steps: the account, a key that can only trade, the settings, the
// facts. Nothing here closes by accident, and the pasted key is never kept.
import { $, h, icon } from "./dom.js";
import { post } from "./api.js";
import { money, round } from "./format.js";
import { toast } from "./dialog.js";
import { RISK, RISK_NAMES, MIN_BUDGET, MAX_BUDGET } from "./rules.js";
import { send } from "./hero.js";
import { wallets as found, lookForWallets } from "./wallets.js";

const KEY_PAGE = "https://app.hyperliquid.xyz/API";

export function golive(state, drain) {
  const dialog = $("live");
  const body = $("live-body");
  let flow; // null while closed

  const close = () => {
    flow = null;
    dialog.close();
    body.replaceChildren();
  };
  $("live-close").addEventListener("click", close);
  dialog.addEventListener("cancel", (e) => e.preventDefault());
  // A browser closes a dialog on a second Escape whatever the page says.
  dialog.addEventListener("close", () => flow && dialog.showModal());

  function page(title, step, ...content) {
    $("live-title").textContent = title;
    $("live-step").textContent = step;
    body.replaceChildren(...content.flat().filter(Boolean));
    $("live-title").focus();
  }

  const stepName = (n) => (flow.renew ? "New key" : `Step ${n} of 4`);
  const error = () => h("p", { class: "error", role: "alert", hidden: true });

  function fail(el, message) {
    el.hidden = false;
    el.replaceChildren(icon("alert"), message);
  }

  /** Runs a command for a button and shows what went wrong under it. */
  async function attempt(button, out, command) {
    const mine = flow;
    const held = document.activeElement === button;
    button.disabled = true;
    button.setAttribute("aria-busy", "true");
    out.hidden = true;
    try {
      await command(mine);
    } catch (e) {
      if (flow === mine) fail(out, e.code === 4001 ? "You declined in the wallet. Nothing changed." : e.message || "The wallet did not answer.");
    } finally {
      button.disabled = false;
      button.removeAttribute("aria-busy");
      if (held && button.isConnected && [document.body, dialog].includes(document.activeElement)) button.focus();
    }
  }

  const still = (mine) => flow === mine; // the dialog may be closed meanwhile

  // What the bot is asked to do goes on whether or not the dialog is open. So while
  // it runs, the dialog stays, nothing in it can be pressed, and the button says why.
  async function commit(button, label, command) {
    const off = [...dialog.querySelectorAll("button, input")].filter((el) => !el.disabled);
    for (const el of off) el.disabled = true;
    // A field that is off loses the focus too, and attempt minds only its button.
    const held = document.activeElement;
    const was = button.textContent;
    button.textContent = label;
    try {
      await command();
    } finally {
      for (const el of off) el.disabled = false;
      button.textContent = was;
      if (held.isConnected && [document.body, dialog].includes(document.activeElement)) held.focus();
    }
  }

  function accountStep() {
    const out = error();
    const result = h("div", { "aria-live": "polite" });
    const input = h("input", { id: "address", type: "text", autocomplete: "off", spellcheck: "false", placeholder: "0x\u2026", value: flow.address, maxlength: 42 });
    const check = h("button", { type: "submit", class: "btn primary" }, "Check this account");
    const look = async (mine) => {
      const answer = await post("/api/live/check", { address: mine.address });
      if (!still(mine)) return;
      mine.check = answer;
      showCheck(result, answer, () => attempt(check, out, look));
    };
    input.addEventListener("input", () => {
      flow.wallet = flow.check = null;
      result.replaceChildren();
      check.hidden = false;
    });
    const connect = found().map(({ info, provider }) => {
      const button = h("button", { type: "button", class: "btn wallet" },
        /^data:image\//.test(info.icon || "") && h("img", { src: info.icon, alt: "", width: 24, height: 24 }), `Connect ${info.name}`);
      button.addEventListener("click", () => attempt(button, out, async (mine) => {
        const accounts = await provider.request({ method: "eth_requestAccounts" });
        if (!still(mine) || !accounts?.length) return;
        mine.wallet = provider;
        mine.address = input.value = accounts[0].toLowerCase();
        await look(mine);
      }));
      return button;
    });
    page("Which account should it trade?", stepName(1),
      h("p", null, "Use a Hyperliquid account that only the bot trades on, with the USDC you want it to work with. Looking at it changes nothing."),
      connect.length ? [h("div", { class: "wallets" }, connect), h("p", { class: "or" }, "or enter the address")] : null,
      h("form", {
        novalidate: true, onsubmit: (e) => {
          e.preventDefault();
          flow.address = input.value.trim().toLowerCase();
          attempt(check, out, look);
        },
      }, h("label", { for: "address" }, "Account address"), input, out, result, h("div", { class: "buttons" }, check)));
    if (flow.check) showCheck(result, flow.check, () => attempt(check, out, look));
  }

  // With too little USDC on the account, coins that are not needed can fill it. When the
  // drain closes, the account is looked at again.
  function offer(c, again) {
    const mine = flow;
    const back = async () => {
      if (!still(mine)) return;
      await again();
      // The new answer replaced what had the focus.
      if (still(mine) && !dialog.contains(document.activeElement)) (dialog.querySelector(".offer .btn") || $("live-title")).focus();
    };
    return h("div", { class: "offer" },
      h("p", null, `Do you have coins that you do not want? Turn them into USDC on this account. The bot needs at least $${MIN_BUDGET} on it.`),
      h("button", {
        type: "button", class: "btn",
        onclick: () => drain.open({ address: c.address, back }),
      }, "Flush coins into this account"));
  }

  function showCheck(result, c, again) {
    const blocked = c.blocks.length > 0;
    result.replaceChildren(
      h("dl", { class: "rows" },
        h("div", null, h("dt", null, "USDC"), h("dd", null, money(c.usdc))),
        h("div", null, h("dt", null, "HXMR"), h("dd", null, c.hxmr ? `${c.hxmr} worth ${money(c.hxmrUsd)}` : "None"))),
      ...c.blocks.map((t) => h("p", { class: "error" }, icon("cross"), t)),
      ...c.notes.map((t) => h("p", { class: "note" }, icon("info"), t)),
      // Before the bot is live, only a wallet in this browser can show whose the account is.
      ...(c.short && found().length ? [offer(c, again)] : []),
      blocked
        ? h("p", { class: "quiet" }, "Solve this first, then check the account again.")
        : h("div", { class: "buttons" }, h("button", { type: "button", class: "btn primary", onclick: () => (c.key ? settingsStep() : keyStep()) }, "Continue")),
    );
    // Once the account is fine, the one button to see is the one that moves on.
    result.closest("form").querySelector("[type=submit]").hidden = !blocked;
    if (!blocked) result.querySelector(".btn.primary").focus();
    result.scrollIntoView({ block: "nearest" });
  }

  function keyStep() {
    const out = error();
    const done = (mine) => {
      if (!still(mine)) return;
      if (mine.renew) {
        close();
        toast("New key approved.");
      } else settingsStep();
    };
    const key = h("input", { id: "key", type: "password", autocomplete: "off", spellcheck: "false" });
    const paste = h("button", { type: "submit", class: "btn" }, "Use this key");
    const manual = h("form", {
      novalidate: true, onsubmit: (e) => {
        e.preventDefault();
        attempt(paste, out, async (mine) => {
          const secret = key.value;
          key.value = "";
          await commit(paste, "Checking the key\u2026", () => post("/api/live/key", { address: mine.address, key: secret }));
          done(mine);
        });
      },
    },
    h("ol", null,
      h("li", null, "Open ", h("a", { href: KEY_PAGE, target: "_blank", rel: "noopener noreferrer" }, "app.hyperliquid.xyz/API"), " and connect the account."),
      h("li", null, "Give the API wallet a name, press Generate, then Authorise."),
      h("li", null, "Copy its private key and paste it here. Never paste the key of the account itself.")),
    h("label", { for: "key" }, "API wallet private key"), key, h("div", { class: "buttons" }, paste));

    // The wallet that was connected, or else each one that the browser has.
    const signers = flow.wallet ? [{ info: { name: "your wallet" }, provider: flow.wallet }] : found();
    const buttons = signers.map(({ info, provider }) => {
      const button = h("button", { type: "button", class: "btn primary" }, `Sign with ${info.name}`);
      button.addEventListener("click", () => attempt(button, out, async (mine) => {
        const accounts = await provider.request({ method: "eth_requestAccounts" });
        const account = accounts.find((a) => a.toLowerCase() === mine.address) || accounts[0];
        const chainId = Number(await provider.request({ method: "eth_chainId" }));
        if (!still(mine) || !button.isConnected) return; // cancelled, or gone back
        const message = await post("/api/live/approval", { address: mine.address, chainId });
        const signature = await provider.request({ method: "eth_signTypedData_v4", params: [account, JSON.stringify(message)] });
        // A wallet can take its time. Whoever left meanwhile approves nothing.
        if (!still(mine) || !button.isConnected) return;
        await commit(button, "Approving\u2026", () => post("/api/live/approve", { signature }));
        done(mine);
      }));
      return button;
    });
    const sign = buttons.length ? [h("p", null, "Your wallet shows a message that names a new API wallet. Signing it costs nothing and moves no money."), h("div", { class: "buttons start" }, buttons)] : null;
    page("Give the bot a key that can only trade", stepName(2),
      h("div", { class: "can" },
        h("p", null, icon("check"), "It can place and cancel orders."),
        h("p", null, icon("cross"), "It cannot withdraw or send your money.")),
      sign, out,
      sign ? h("details", null, h("summary", null, "Or paste an API wallet key"), manual) : manual,
      !flow.renew && h("div", { class: "buttons start" }, h("button", { type: "button", class: "btn quiet-btn", onclick: accountStep }, "Back")));
  }

  function settingsStep() {
    const c = flow.check;
    const have = Math.floor(c.usdc + c.hxmrUsd);
    flow.budget ||= Math.max(MIN_BUDGET, Math.min(state().controls.budget, have, MAX_BUDGET));
    flow.risk ||= state().controls.risk;
    const out = error();
    const input = h("input", { id: "live-budget", type: "number", inputmode: "numeric", min: MIN_BUDGET, max: Math.min(have, MAX_BUDGET), step: "any", value: flow.budget });
    const words = h("p", { class: "quiet", "aria-live": "polite" });
    const say = () => {
      const share = RISK[flow.risk];
      words.textContent = `Up to ${round(share.cap * flow.budget)} in HXMR. Loss limit ${round(share.day * flow.budget)} a day, ${round(share.total * flow.budget)} in total.`;
    };
    input.addEventListener("input", () => {
      out.hidden = true;
      flow.budget = input.valueAsNumber || 0;
      say();
    });
    say();
    page("How much, and how boldly?", stepName(3),
      h("form", {
        novalidate: true, onsubmit: (e) => {
          e.preventDefault();
          if (!(flow.budget >= MIN_BUDGET && flow.budget <= MAX_BUDGET)) return fail(out, `The budget must be between ${round(MIN_BUDGET)} and ${round(MAX_BUDGET)}.`);
          if (flow.budget > have * 1.01) return fail(out, `The account holds ${round(have)}. Choose that or less.`);
          factsStep();
        },
      },
      h("label", { for: "live-budget" }, `Budget in dollars. The account holds ${round(have)}.`), input,
      h("fieldset", null, h("legend", null, "Risk"),
        h("div", { class: "seg wide" }, Object.keys(RISK).map((k) =>
          h("label", null, h("input", { type: "radio", name: "live-risk", value: k, checked: k === flow.risk, onchange: () => { flow.risk = k; say(); } }), h("span", null, RISK_NAMES[k]))))),
      words, out,
      h("div", { class: "buttons" },
        h("button", { type: "button", class: "btn quiet-btn", onclick: accountStep }, "Back"),
        h("button", { type: "submit", class: "btn primary" }, "Continue"))));
  }

  function factsStep() {
    const c = flow.check;
    const out = error();
    const start = h("button", { type: "submit", class: "btn primary", disabled: true }, "Start trading with real money");
    const again = h("input", { id: "again", type: "number", inputmode: "numeric", autocomplete: "off", step: "any" });
    again.addEventListener("input", () => (start.disabled = again.valueAsNumber !== flow.budget));
    const cap = RISK[flow.risk].cap * flow.budget;
    // What is in HXMR already can be more than the bot would buy; then that is at stake.
    const inHXMR = c.hxmrUsd >= cap + 1
      ? `${round(c.hxmrUsd)} of it sits in HXMR now, which is a claim on Wagyu. That is more than the bot buys up to. Wagyu holds the Monero.`
      : `Up to ${round(cap)} of it sits in HXMR, which is a claim on Wagyu. Wagyu holds the Monero.`;
    page("Read this before you start", stepName(4),
      h("ul", { class: "facts" },
        h("li", null, `On the first day the bot uses ${round(Math.max(flow.budget / 4, MIN_BUDGET))}: a quarter of the budget, but at least ${round(MIN_BUDGET)}.`),
        h("li", null, `The most you can lose is the whole balance of this account, now ${money(c.usdc + c.hxmrUsd)}. The loss limits make that unlikely, not impossible.`),
        h("li", null, inHXMR),
        h("li", null, "The bot runs on this computer. Keep it on, awake and online: while it sleeps or is offline, nobody looks after what the bot holds."),
        h("li", null, "Hyperliquid's fees are paid from the profit."),
        h("li", null, "Live trading with this program is new. Start small."),
        state().controls.calls && h("li", null, "Calls for Monero are on: the bot may ask you to sell some of your Monero.")),
      h("form", {
        novalidate: true, onsubmit: (e) => {
          e.preventDefault();
          attempt(start, out, async (mine) => {
            await commit(start, "Starting\u2026", async () => {
              const now = state().controls;
              // The risk is a setting of its own; the budget goes with the start. It is
              // still paper money, so the bot asks for no second yes.
              if (now.risk !== mine.risk) await post("/api/set", { ...now, risk: mine.risk, confirm: false });
              send(await post("/api/live/start", { budget: mine.budget }));
            });
            if (!still(mine)) return;
            close();
            toast("The bot now trades with real money.");
          });
        },
      },
      h("label", { for: "again" }, `To confirm, type the budget again: ${flow.budget}`), again, out,
      h("div", { class: "buttons" }, h("button", { type: "button", class: "btn quiet-btn", onclick: settingsStep }, "Back"), start)));
  }

  function open(next) {
    lookForWallets();
    flow = { address: "", ...next };
    dialog.showModal();
  }

  return {
    open() {
      open({});
      accountStep();
    },
    renew(address) {
      open({ renew: true, address });
      keyStep();
    },
  };
}
