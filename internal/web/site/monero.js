// Monero out and in, through Wagyu's bridge. Taking it out sends HXMR of the live account,
// which only the person's own wallet can sign; sending it in for a call asks for Monero.
// The bot does each step and says how far it is; this page shows it and takes the decision.
import { $, h, icon, text, changed } from "./dom.js";
import { get, post } from "./api.js";
import { clock, when, money } from "./format.js";
import { wallets, lookForWallets } from "./wallets.js";
import { short, link, failure, copy, number, pay, refund, late, countdown, setEnds, unchanging, enterMoves, veil, stale } from "./order.js";

const BRIDGE = "https://wagyu.xyz/bridge";
const QUIET = 700; // ms without typing before the bot asks Wagyu for a quote

// The line at the top, while an order goes on.
const AT = {
  withdraw: {
    stilling: "Taking Monero out: the bot takes its orders down.",
    asking: "Taking Monero out.",
    checking: "Taking Monero out.",
    signing: "A transfer waits for your signature.",
    sending: "The bot is looking for your transfer.",
    awaiting_deposit: "Monero is on its way out.",
    wrong: "The Monero that you took out needs you.",
    processing: "Monero is on its way out.",
  },
  deposit: {
    asking: "A Monero deposit is being made.",
    checking: "A Monero deposit is being checked.",
    awaiting_deposit: "A deposit waits for your Monero.",
    processing: "Your Monero is on its way in.",
    seen: "Wagyu sees your Monero. Do not send again.",
    too_late: "Too late to send for your Monero deposit. The bot waits for Wagyu to end it.",
    wrong: "Send no Monero for your deposit.",
  },
};

// Before anything is signed, the person can stop it.
const STOPPABLE = ["stilling", "asking", "checking", "signing"];

// What to know before HXMR leaves, and before Monero is sent. It stands at the button.
const OUT = [
  "This sends HXMR to Wagyu, and Wagyu pays out Monero. Nobody can take it back.",
  "Wagyu has your money until it pays the Monero. If it does not pay, this program cannot help.",
  "Your Monero address and the amount become known to Wagyu, and the transfer of the HXMR is public.",
];
const IN = [
  "This sells your Monero. The bot hedges it when it arrives and sells it at the best price it can get, but no price is promised.",
  "To get Monero back costs 2% through the bridge, and 2.4 to 3.5% as a swap.",
  "The deposit ties this Monero to a public account at Hyperliquid.",
];

const facts = (lines) => h("ul", { class: "facts" }, lines.map((l) => h("li", null, l)));
const row = (label, value) => h("div", null, h("dt", null, label), h("dd", null, value));

// An address with its first and last six letters marked, which a person compares.
const compared = (a) => h("code", null, h("mark", null, a.slice(0, 6)), a.slice(6, -6), h("mark", null, a.slice(-6)));

export function monero(state, swaps) {
  const dialog = $("monero");
  const body = $("monero-body");
  let flow = null; // what the dialog was opened for; null while it is closed
  let view;
  let seen; // the change of the drain that it shows
  let asking; // the change that an answer is being waited for
  const cover = veil(body);
  let asked = 0;
  let ticking;
  let parts;

  $("monero-close").addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => {
    flow = null;
    clearInterval(ticking);
    cover.lift();
    body.replaceChildren();
  });
  $("take-monero").addEventListener("click", () => open("withdraw"));
  document.addEventListener("visibilitychange", () => flow && !document.hidden && refresh());

  // Takes the address for Monero away, in the words that the bot itself then uses.
  const gone = (o) => late(o, "Monero", "it", "send nothing. The bot can call for Monero again once this order has ended");

  // The time to send, or to sign, is over. The bot may not answer any more, so the page
  // takes an address away by itself.
  function ended(id) {
    const o = view.orders.find((x) => String(x.id) === id);
    if (o?.deposit) {
      gone(o);
      orders();
    }
    refresh();
  }

  const tick = () => countdown(body, ended);

  function open(kind) {
    lookForWallets();
    flow = { kind, refunds: {} };
    parts = null;
    seen = asking = undefined;
    text($("monero-title"), kind === "deposit" ? "Send Monero for the call" : "Take Monero out");
    body.replaceChildren(h("p", { class: "quiet" }, "Looking\u2026"));
    dialog.showModal();
    $("monero-title").focus();
    ticking = setInterval(tick, 1000);
    refresh();
  }

  async function refresh() {
    const n = ++asked;
    const rev = state()?.drain?.rev;
    asking = rev;
    try {
      const answer = await get("/api/drain");
      if (!flow || n !== asked) return;
      // Only now: a request that fails is made again with the next state of the bot.
      seen = rev;
      show(answer);
      if (state()?.drain?.rev === rev) cover.lift();
    } catch (e) {
      if (flow && n === asked && !parts) body.replaceChildren(failure(e.message));
    } finally {
      if (n === asked) asking = undefined;
    }
  }

  // Whether the dialog that asked is still the one that is open.
  function current() {
    const mine = flow;
    return () => flow === mine;
  }

  function show(answer) {
    view = answer;
    for (const o of view.orders) if (o.kind && o.deposit && o.deposit.left <= 0) gone(o);
    if (!parts) build();
    orders();
    const mine = view.orders.filter((o) => o.kind);
    setEnds(body, mine);
    tick();
  }

  // The regions stay while the dialog is open, so that what somebody types stays too.
  function build() {
    parts = {
      stale: stale(),
      down: h("p", { class: "note", hidden: true }, icon("info"), "Wagyu does not answer right now. The bot asks again, and trading goes on."),
      newest: h("div"),
      start: h("div"),
      older: h("div"),
      said: h("p", { class: "sr", role: "status" }),
    };
    body.replaceChildren(...Object.values(parts));
  }

  function orders() {
    const [newest, ...older] = view.orders.filter((o) => o.kind);
    // A finished order of the other way is history, and does not head this dialog.
    const head = newest && (newest.open || newest.kind === flow.kind) ? newest : null;
    const past = head ? older : [newest, ...older].filter(Boolean);
    parts.down.hidden = !view.down;
    const key = unchanging(view.orders);
    if (parts.newest.dataset.key !== key) {
      parts.newest.dataset.key = key;
      const held = [parts.newest, parts.older].some((el) => el.contains(document.activeElement));
      const open = new Set([...parts.older.querySelectorAll("details[open]")].map((d) => d.dataset.id));
      parts.newest.replaceChildren(...(head ? [card(head)] : []));
      parts.older.replaceChildren(
        ...past.filter((o) => o.open).map(card),
        ...(past.some((o) => !o.open) ? [h("h3", null, "Earlier")] : []),
        ...past.filter((o) => !o.open).map((o) => h("details", { class: "past", "data-id": o.id, open: open.has(String(o.id)) },
          h("summary", null, `${when(o.made)}, ${o.amount} ${o.coin.symbol}: ${o.title}`),
          o.text.map((t) => h("p", null, t)),
          paid(o),
          number(o, parts.said))));
      if (held) parts.newest.querySelector("h3")?.focus();
      if (head) text(parts.said, head.title);
    }
    start();
  }

  // The form for a new order, or why there is none.
  function start() {
    const kind = flow.kind;
    const why = view.busy ? (view.orders.some((o) => !o.kind && o.open) ? "swap" : "busy")
      : !view.live ? "paper"
      : kind === "deposit" && !(view.call > 0) ? "nocall"
      : kind === "withdraw" && !wallets().length ? "nowallet" : "";
    const key = JSON.stringify([kind, why]);
    if (parts.start.dataset.key === key) {
      parts.start.querySelector("[data-holds]")?.replaceChildren(holding());
      // What a call takes changes while it stands.
      const label = parts.start.querySelector('label[for="monero-amount"][data-call]');
      if (label) {
        const input = parts.start.querySelector("#monero-amount");
        text(label, takes());
        if (input.value === input.defaultValue) input.value = most();
        input.defaultValue = most();
      }
      return;
    }
    parts.start.dataset.key = key;
    const byHand = kind === "withdraw" ? hand() : "";
    switch (why) {
      case "swap":
        parts.start.replaceChildren(h("p", { class: "note" }, icon("info"), "A swap is unfinished. It has to end before this can start."),
          h("div", { class: "buttons start" }, h("button", { type: "button", class: "btn", onclick: () => { dialog.close(); swaps().open(); } }, "Show the swap")));
        return;
      case "busy":
        parts.start.replaceChildren();
        return;
      case "paper":
        parts.start.replaceChildren(h("p", { class: "note" }, icon("info"), "This needs the live account. The bot trades on paper now."));
        return;
      case "nocall":
        parts.start.replaceChildren(h("p", { class: "note" }, icon("info"), "No call stands now, so the bot asks for no Monero."));
        return;
      case "nowallet":
        parts.start.replaceChildren(h("p", { class: "note" }, icon("info"), "This browser has no wallet, so the bot cannot take it out for you. You can do it by hand."), byHand);
        byHand.open = true;
        return;
      default:
        parts.start.replaceChildren(kind === "deposit" ? depositForm() : outForm(), byHand);
    }
  }

  function hand() {
    return h("details", { class: "past hand" },
      h("summary", null, "The wallet of this account is not in this browser?"),
      h("p", null, "Do it by hand:"),
      h("ol", null,
        h("li", null, "Stop the bot with the button at the top, and keep the HXMR. Its offers then no longer hold the HXMR. Sell instead only if you want USDC."),
        h("li", null, "Open ", link(BRIDGE, "wagyu.xyz/bridge"), " in the browser that has the wallet of the account."),
        h("li", null, "Withdraw HXMR there to your Monero address. Compare the address before you sign."),
        h("li", null, "Start the bot again.")));
  }

  const holding = () => `The account holds ${view.hxmr} HXMR, also what rests in the bot's offers.`;

  const most = () => (Math.floor(view.call * 100) / 100).toString();
  const takes = () => `How much? The call takes up to ${(Math.floor(view.call * 100) / 100).toFixed(2)} XMR. A deposit is at least ${view.least} XMR.`;

  // Shared by both forms: the errors, and one request at a time.
  function submit(button, words, out, path, request, done, failed) {
    return async (event) => {
      event.preventDefault();
      const q = request();
      if (!q || button.disabled) return;
      const same = current();
      button.disabled = true;
      text(button, "Working\u2026");
      out.replaceChildren();
      try {
        const answer = await post(path, q);
        if (!same()) return;
        done();
        show(answer);
        parts.newest.querySelector("h3")?.focus();
        parts.newest.scrollIntoView({ block: "nearest" });
      } catch (error) {
        if (same()) {
          out.replaceChildren(failure(error.message));
          failed?.();
        }
      } finally {
        button.disabled = false;
        text(button, words);
      }
    };
  }

  const field = (id, label, attrs) => {
    const input = h("input", { id, type: "text", autocomplete: "off", spellcheck: "false", ...attrs });
    return [h("label", { for: id }, label), input];
  };

  function outForm() {
    const [amountLabel, amount] = field("monero-amount", "How much? In XMR, which is the same as HXMR.", { inputmode: "decimal" });
    const [addressLabel, address] = field("monero-address", "Your Monero address");
    const estimate = h("div", { "aria-live": "polite" });
    const out = h("div", { "aria-live": "polite" });
    const words = "Take the orders down";
    const button = h("button", { type: "submit", class: "btn primary" }, words);
    const decide = h("div", { hidden: true },
      facts(OUT),
      h("p", { class: "quiet" }, "Next, the bot takes its orders down. Then you compare two addresses and sign one transfer in your wallet, within 2 minutes. The bot places no orders until the HXMR has left, or you cancel."),
      out, h("div", { class: "buttons" }, button));
    let timer;
    let quoted = 0;
    const request = () => (amount.value.trim() && address.value.trim() ? { amount: amount.value.trim(), address: address.value.trim() } : null);
    let estimated; // the estimate that is on the screen
    // keep leaves the reason why nothing was done on the screen.
    function quote(keep) {
      clearTimeout(timer);
      const n = ++quoted;
      decide.hidden = true;
      if (keep !== true) out.replaceChildren();
      const q = request();
      if (!q) return estimate.replaceChildren();
      estimate.replaceChildren(h("p", { class: "quiet" }, "Asking Wagyu what it brings\u2026"));
      timer = setTimeout(async () => {
        try {
          const e = await post("/api/drain/out/quote", q);
          if (!flow || n !== quoted) return;
          estimated = e;
          estimate.replaceChildren(
            h("dl", { class: "rows" },
              row("You send", `${e.amount} HXMR, worth about $${e.value}`),
              row("About this much arrives", `${e.arrives} XMR`),
              row("Wagyu's fee", `${e.fee}\u00a0XMR (${e.feePercent}%)`),
              row("Hyperliquid's charge", `${e.usdc}\u00a0USDC (${e.usdcPercent}%)`),
              row("Buying back the hedge costs about", `$${e.hedge} (${e.hedgePercent}%)`)),
            h("p", { class: "quiet" }, "The percentages are of the amount. Wagyu does not guarantee what arrives."),
            e.dear ? h("p", { class: "note" }, icon("info"), "Under $50, the fixed charge of 1 USDC makes this dear.") : "",
            e.first ? h("p", { class: "note" }, icon("info"), "The first time, take out a small amount and wait until it has arrived.") : "");
          decide.hidden = false;
        } catch (error) {
          if (flow && n === quoted) estimate.replaceChildren(failure(error.message));
        }
      }, QUIET);
    }
    amount.addEventListener("input", quote);
    address.addEventListener("input", quote);
    return enterMoves(h("form", { novalidate: true, onsubmit: submit(button, words, out, "/api/drain/out", () => (decide.hidden ? null : { ...request(), seenAccount: estimated.account, seenOut: estimated.out }), () => { amount.value = ""; quote(); }, () => quote(true)) },
      h("p", { class: "to", "data-holds": true }, holding()),
      amountLabel, amount, addressLabel, address, estimate, decide), button);
  }

  function depositForm() {
    const [amountLabel, amount] = field("monero-amount", takes(), { inputmode: "decimal", value: most() });
    amountLabel.dataset.call = "";
    const [addressLabel, address] = field("monero-address", "A Monero address of your own, for a refund");
    const out = h("div", { "aria-live": "polite" });
    const words = "Get a Monero address";
    const button = h("button", { type: "submit", class: "btn primary" }, words);
    const request = () => (amount.value.trim() && address.value.trim() ? { amount: amount.value.trim(), address: address.value.trim() } : null);
    return enterMoves(h("form", { novalidate: true, onsubmit: submit(button, words, out, "/api/drain/in", request, () => {}) },
      amountLabel, amount, addressLabel, address, facts(IN),
      h("p", { class: "quiet" }, "The next step shows where to send the Monero. Nothing is sold until you send it. The bot buys no HXMR while it waits for yours."),
      out, h("div", { class: "buttons" }, button)), button);
  }

  // The button that was pressed is gone, so the keyboard moves to what became of it.
  function decided(answer) {
    show(answer);
    parts.newest.querySelector("h3")?.focus();
  }

  // Where the Monero goes once the HXMR has left, and the transaction that paid it.
  function paid(o) {
    return [
      o.paysTo && h("p", { class: "quiet" }, "Monero address ", compared(o.paysTo)),
      o.txid && h("p", { class: "quiet" }, "Transaction ", h("code", null, o.txid), " ", copy(o.txid, "the transaction id", parts.said)),
    ];
  }

  function card(o) {
    const cancel = o.kind === "withdraw" && STOPPABLE.includes(o.state);
    return h("article", { class: "swap" },
      h("h3", { tabindex: "-1" }, o.title),
      h("p", { class: "quiet" }, `${when(o.made)}, ${o.amount} ${o.coin.symbol}${o.expected ? `, about ${o.expected} XMR expected` : ""}`),
      o.text.map((t) => h("p", null, t)),
      o.sign && sign(o),
      // Sending the Monero is what cannot be undone, so what to know stands here too.
      o.deposit && pay(o, parts.said, {
        amount: "Send", qr: "The address and the amount as a QR code for a Monero wallet",
        more: facts([...IN, "Once you send it, nobody can take it back. If you send nothing, nothing is sold."]),
      }),
      o.refund && refund(o, flow, current(), show),
      paid(o),
      number(o, parts.said),
      cancel && !o.sign && h("div", { class: "buttons start" }, cancelButton(o)));
  }

  function cancelButton(o) {
    const button = h("button", { type: "button", class: "btn", "data-cancel": true }, "Cancel");
    button.addEventListener("click", async () => {
      const same = current();
      button.disabled = true;
      try {
        const answer = await post("/api/drain/out/cancel", { id: o.id });
        if (same()) decided(answer);
      } catch (error) {
        if (same()) button.after(failure(error.message));
      }
    });
    return button;
  }

  // What is compared before the wallet opens, and the signature. The wallet shows only the
  // address at Hyperliquid.
  function sign(o) {
    const s = o.sign;
    const out = h("div", { "aria-live": "polite" });
    const buttons = wallets().map(({ info, provider }) => {
      const button = h("button", { type: "button", class: "btn primary" }, `Sign with ${info.name}`);
      button.addEventListener("click", () => signWith(o, provider, button, out));
      return button;
    });
    return h("div", { class: "pay sign" },
      h("p", { class: "countdown", "data-order": o.id }),
      h("dl", null,
        h("dt", null, "You send"), h("dd", null, h("span", { class: "value" }, `${s.amount} HXMR`)),
        h("dt", null, "Your wallet shows the amount and this address at Hyperliquid, not your Monero address"), h("dd", null, h("span", { class: "value" }, h("code", null, s.to))),
        h("dt", null, "Wagyu pays the Monero to"), h("dd", null, h("span", { class: "value" }, compared(s.monero)))),
      h("p", { class: "note" }, icon("info"), "Compare the first and the last six letters with your Monero wallet."),
      facts(OUT),
      h("p", null, buttons.length ? `Sign with the account ${short(o.account)}.`
        : "This browser has no wallet. Sign in the browser that has the wallet of the account, or cancel."),
      out,
      h("div", { class: "buttons" }, cancelButton(o), buttons));
  }

  async function signWith(o, provider, button, out) {
    const same = current();
    button.disabled = true;
    out.replaceChildren();
    try {
      const accounts = await provider.request({ method: "eth_requestAccounts" });
      const account = accounts.find((a) => a.toLowerCase() === o.account.toLowerCase());
      if (!account) throw new Error(`The wallet did not offer ${short(o.account)}. Choose that account in it and try again.`);
      const chainId = Number(await provider.request({ method: "eth_chainId" }));
      const message = await post("/api/drain/out/message", { id: o.id, chainId });
      const signature = await provider.request({ method: "eth_signTypedData_v4", params: [account, JSON.stringify(message)] });
      if (!same()) return;
      const answer = await post("/api/drain/out/sign", { id: o.id, signature });
      if (same()) decided(answer);
    } catch (e) {
      if (same()) out.replaceChildren(failure(e.code === 4001 ? "You declined in the wallet. Nothing was sent." : e.message || "The wallet did not answer."));
    } finally {
      button.disabled = false;
    }
  }

  // The card for a call that stands. It goes when the call does.
  function call(s) {
    const el = $("call");
    const now = s.calls?.now;
    el.hidden = !now;
    if (!changed("call", now ? [now.xmr.toFixed(2), now.premium, now.usual, now.since, s.calls.earned, s.calls.followed] : null)) return;
    if (!now) return el.replaceChildren();
    const percent = (bps) => `${(bps / 100).toFixed(2)}%`;
    el.replaceChildren(
      h("h2", { id: "h-call" }, "The bot would take Monero now"),
      h("p", null, `If you want to sell some Monero anyway, it can take up to ${now.xmr.toFixed(2)} XMR. The bot trades on meanwhile, so this can end before you send any.`),
      h("dl", { class: "rows" },
        row("HXMR above Monero now", percent(now.premium)),
        row("Usually", percent(now.usual)),
        row("Since", clock(now.since)),
        row(`Calls on paper, ${s.calls.followed} followed`, `${s.calls.earned < 0 ? "lost" : "earned"} ${money(Math.abs(s.calls.earned))}`)),
      h("p", { class: "quiet" }, "No price is promised, and what calls did on paper says little about the next one."),
      h("div", { class: "buttons start" }, h("button", { type: "button", class: "btn primary", onclick: () => open("deposit") }, "Send Monero")));
  }

  return {
    open,
    line: (d) => AT[d.kind]?.[d.state] || "A Monero order is under way.",
    part(s) {
      call(s);
      $("take-monero").hidden = s.mode !== "live";
      const d = s.drain;
      if (flow && d && d.rev !== seen) {
        cover.drop();
        if (d.rev !== asking) refresh();
      } else if (flow && asking === undefined && parts && view && flow.kind === "deposit" && (view.call || 0).toFixed(2) !== (s.calls?.now?.xmr || 0).toFixed(2)) {
        refresh(); // a call has begun, changed or ended
      }
    },
  };
}
