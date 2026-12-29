// The drain: a coin that a person has becomes USDC on their Hyperliquid account, by a swap
// at Wagyu. The bot follows each order itself, whether this page is open or not; the page
// shows what the bot says of it. Money moves only when the person sends the coins.
import { $, h, svg, icon, text } from "./dom.js";
import { get, post } from "./api.js";
import { when } from "./format.js";
import { wallets, lookForWallets } from "./wallets.js";
import { short, link, failure, copy, number, refund, late, countdown, setEnds, unchanging } from "./order.js";

const POLICY = "https://docs.wagyu.xyz/compliance-policy";
const QUIET = 700; // ms without typing before the bot asks Wagyu for a quote

// The line at the top, while an order goes on.
const AT = {
  asking: "A swap is being made.",
  checking: "A swap is being checked.",
  awaiting_deposit: "A swap waits for your coins.",
  processing: "A swap is under way.",
  action_required: "A swap needs you.",
  paused: "A swap is paused.",
  seen: "Wagyu sees your deposit. Do not send again.",
  wrong: "Do not send anything for your swap.",
};

// A coin that is not on the list has only the words of its maker.
const named = (c) => (c.listed ? c.symbol : `\u201c${c.symbol}\u201d`);

// monero is the dialog of the bridge, whose orders the line at the top also names.
export function drain(state, monero) {
  const dialog = $("drain");
  const body = $("drain-body");
  let flow = null; // what the dialog was opened for; null while it is closed
  let view; // the newest answer of the bot
  let seen; // the change of the drain that it shows
  let asked = 0; // counts the answers that are waited for, so that only the newest counts
  let ticking;
  let parts; // the regions of the open dialog
  const headline = $("drain-title").textContent;

  // The joke and the sentence about $20 are for a new swap. Where money is on its way, the
  // words are literal.
  function heading(asks, orders) {
    text($("drain-title"), asks ? headline : orders === 1 ? "Your swap" : orders ? "Your swaps" : "Swaps");
    $("drain-icon").toggleAttribute("hidden", !asks);
    $("drain-rule").hidden = !asks;
  }

  $("drain-close").addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => {
    const back = flow?.back;
    flow = null;
    clearInterval(ticking);
    body.replaceChildren();
    back?.();
  });
  $("swap-open").addEventListener("click", () => {
    const kind = state()?.drain?.kind;
    if (kind) monero.open(kind);
    else open();
  });
  $("add-money").addEventListener("click", () => open());
  $("your-swaps").addEventListener("click", () => open());
  // A computer that slept did not count the seconds, so the bot is asked again.
  document.addEventListener("visibilitychange", () => flow && !document.hidden && refresh());

  function open(how = {}) {
    lookForWallets();
    flow = { ...how, another: !!how.address, refunds: {} }; // go-live asks for a new swap
    parts = null;
    body.replaceChildren(h("p", { class: "quiet" }, "Looking\u2026"));
    heading(!state()?.drain || !!state().drain.kind, 1); // the answer may say otherwise
    dialog.showModal();
    $("drain-title").focus();
    ticking = setInterval(tick, 1000);
    refresh();
  }

  async function refresh() {
    const n = ++asked;
    try {
      const rev = state()?.drain?.rev;
      const answer = await get("/api/drain");
      if (!flow || n !== asked) return;
      seen = rev;
      show(answer);
    } catch (e) {
      if (flow && n === asked && !parts) body.replaceChildren(failure(e.message));
    }
  }

  const tick = () => countdown(body, ended);

  // The time to send is over. The bot may not answer any more, so the page takes the
  // address away by itself.
  function ended(id) {
    const o = view.orders.find((x) => String(x.id) === id);
    if (o?.deposit) late(o, "coins", "them");
    orders();
    refresh();
  }

  function show(answer) {
    // The orders of the Monero bridge have a dialog of their own.
    view = { ...answer, orders: answer.orders.filter((o) => !o.kind), bridged: answer.orders.find((o) => o.kind && o.open)?.kind };
    const first = !parts;
    if (first) build();
    for (const o of view.orders) if (o.deposit && o.deposit.left <= 0) late(o, "coins", "them");
    account();
    orders();
    setEnds(body, view.orders);
    tick();
    // Somebody who comes back to an order lands on it.
    if (first && parts.account.hidden) parts.newest.querySelector("h3")?.focus();
  }

  // The regions stay while the dialog is open, so that what somebody types stays too.
  function build() {
    parts = {
      down: h("p", { class: "note", hidden: true }, icon("info"), "Wagyu does not answer right now. The bot asks again, and trading goes on."),
      newest: h("div"),
      another: h("div", { class: "buttons start", hidden: true }, h("button", {
        type: "button", class: "btn", onclick: () => {
          flow.another = true;
          orders();
          (parts.form.hidden ? parts.account.querySelector("button") : parts.form.querySelector("select"))?.focus();
        },
      }, "Flush another coin")),
      account: h("div"),
      // A Monero order keeps a new swap back.
      bridged: h("div", { hidden: true }, h("p", { class: "note" }, icon("info"), "A Monero order is unfinished. It has to end before the next swap."),
        h("div", { class: "buttons start" }, h("button", {
          type: "button", class: "btn", onclick: () => {
            dialog.close();
            monero.open(view.bridged);
          },
        }, "Show the Monero order"))),
      form: form(),
      older: h("div"),
      said: h("p", { class: "sr", role: "status" }),
    };
    body.replaceChildren(...Object.values(parts));
  }

  // Who gets the USDC, or else the way to show whose it is to be.
  function account() {
    const key = JSON.stringify([view.account, view.live, flow.other]);
    if (parts.account.dataset.key === key) return;
    parts.account.dataset.key = key;
    parts.form.requote(); // an estimate is for one account
    if (view.account && !flow.other) {
      const another = h("button", {
        type: "button", class: "btn quiet-btn another", onclick: () => {
          flow.other = true;
          account();
          orders();
          parts.account.querySelector("button")?.focus();
        },
      }, "Use another account");
      parts.account.replaceChildren(h("p", { class: "to" }, view.live
        ? `A new swap goes to the account of the live bot, ${view.account}.`
        : `A new swap goes to the Hyperliquid account ${view.account}. A wallet signed for it: check that it is yours.`),
      ...(view.live ? [] : [another]));
      return;
    }
    const out = h("div", { "aria-live": "polite" });
    const wanted = flow.address;
    const keep = view.account && h("button", {
      type: "button", class: "btn quiet-btn another", onclick: () => {
        flow.other = false;
        account();
        orders();
        parts.form.querySelector("select").focus();
      },
    }, `Keep ${short(view.account)}`);
    const buttons = wallets().map(({ info, provider }) => {
      const button = h("button", { type: "button", class: "btn primary" }, `Sign with ${info.name}`);
      button.addEventListener("click", () => prove(button, out, provider, wanted));
      return button;
    });
    parts.account.replaceChildren(
      h("h3", null, "Which account gets the USDC?"),
      h("p", null, "The USDC goes only to an account that you show is yours. Your wallet signs a short message. It costs nothing and moves no money."),
      wanted && buttons.length ? h("p", null, `Choose ${short(wanted)} in your wallet.`) : "",
      buttons.length
        ? h("div", { class: "buttons start" }, buttons)
        : h("p", { class: "note" }, icon("info"), "This browser has no wallet. Without one, you can use the drain once the bot is live."),
      out,
      keep || "");
  }

  async function prove(button, out, provider, wanted) {
    const mine = flow;
    button.disabled = true;
    out.replaceChildren();
    try {
      const accounts = await provider.request({ method: "eth_requestAccounts" });
      const chosen = wanted ? accounts.find((a) => a.toLowerCase() === wanted) : accounts[0];
      if (!chosen) throw new Error(wanted ? `The wallet did not offer ${short(wanted)}. Choose it there and try again.` : "The wallet offered no account.");
      const { text: message } = await post("/api/drain/challenge", { address: chosen });
      // personal_sign takes the text in hex.
      const hex = "0x" + [...new TextEncoder().encode(message)].map((b) => b.toString(16).padStart(2, "0")).join("");
      const signature = await provider.request({ method: "personal_sign", params: [hex, chosen] });
      if (flow !== mine) return;
      const answer = await post("/api/drain/prove", { signature });
      if (flow !== mine) return;
      flow.other = false;
      show(answer);
      parts.form.querySelector("select").focus();
    } catch (e) {
      if (flow === mine) out.replaceChildren(failure(e.code === 4001 ? "You declined in the wallet. Nothing changed." : e.message || "The wallet did not answer."));
    } finally {
      button.disabled = false;
    }
  }

  function orders() {
    const [newest, ...older] = view.orders;
    parts.down.hidden = !view.down;
    // The seconds left are not in it: a card is built again only when it says something else,
    // so that it does not take the keyboard away for nothing.
    const key = unchanging([view.orders, view.live, view.account]);
    if (parts.newest.dataset.key !== key) {
      parts.newest.dataset.key = key;
      // What is rebuilt must not take the keyboard away with it.
      const held = [parts.newest, parts.older].some((el) => el.contains(document.activeElement));
      const open = new Set([...parts.older.querySelectorAll("details[open]")].map((d) => d.dataset.id));
      parts.newest.replaceChildren(...(newest ? [card(newest)] : []));
      // Older orders that still go on are shown whole, because they can need the person.
      parts.older.replaceChildren(
        ...older.filter((o) => o.open).map(card),
        ...(older.some((o) => !o.open) ? [h("h3", null, "Earlier swaps")] : []),
        ...older.filter((o) => !o.open).map((o) => h("details", { class: "past", "data-id": o.id, open: open.has(String(o.id)) },
          h("summary", null, `${when(o.made)}, ${o.amount} ${named(o.coin)}: ${o.title}`),
          o.text.map((t) => h("p", null, t)),
          goes(o),
          number(o, parts.said))));
      if (held) parts.newest.querySelector("h3")?.focus();
      if (newest) text(parts.said, newest.title);
    }
    const asks = !view.busy && (!newest || !!flow.another);
    heading(asks, view.orders.length);
    parts.account.hidden = !asks;
    parts.form.hidden = !asks || !view.account || !!flow.other;
    parts.another.hidden = view.busy || !newest || asks;
    parts.bridged.hidden = !view.bridged;
    text(parts.another.firstChild, newest?.state === "completed" || newest?.state === "refunded" ? "Flush another coin" : "Start again");
  }

  // Whether the dialog that asked is still the one that is open.
  function current() {
    const mine = flow;
    return () => flow === mine;
  }

  // Where the USDC of an order goes. The account of a new swap can be another one.
  function goes(o) {
    if (["refused", "lost", "refunded"].includes(o.state)) return null;
    return h("p", { class: "quiet" }, `The USDC of this swap ${o.state === "completed" ? "went" : "goes"} to ${short(o.account)}.`);
  }

  // A small drain in the heading of the order that was just made.
  function mark() {
    const drawn = $("drain-icon").cloneNode(true);
    drawn.removeAttribute("id");
    drawn.removeAttribute("hidden");
    drawn.classList.add("small");
    return drawn;
  }

  function card(o) {
    const done = o.state === "completed";
    return h("article", { class: "swap" },
      h("h3", { tabindex: "-1" }, o.id === flow.made && mark(), o.title),
      h("p", { class: "quiet" }, `${when(o.made)}, ${o.amount} ${named(o.coin)}${o.expected ? `, about ${o.expected} USDC expected` : ""}`),
      !o.coin.listed && h("p", { class: "quiet" }, `It calls itself \u201c${o.coin.name}\u201d. Anyone can give a coin any name.`),
      o.text.map((t) => h("p", null, t)),
      o.deposit ? pay(o) : goes(o),
      o.refund && refund(o, flow, current(), show),
      number(o, parts.said),
      done && view.live && o.account === view.account && h("div", { class: "buttons start" }, h("button", {
        type: "button", class: "btn", onclick: () => {
          dialog.close();
          $("budget").focus();
          $("settings").scrollIntoView({ block: "start" });
        },
      }, "Open the settings")),
      done && flow.back && h("div", { class: "buttons start" }, h("button", { type: "button", class: "btn primary", onclick: () => dialog.close() }, "Continue going live")));
  }

  // What to send and where. The address is here only while something can be sent to it.
  function pay(o) {
    const d = o.deposit;
    // A coin that is not on the list is told by its contract, not by what it calls itself.
    const stranger = !o.coin.listed && d.contract;
    const coin = stranger ? "of the coin with the contract below" : d.symbol;
    const value = (label, shown, copied, what) => [
      h("dt", null, label),
      h("dd", null, h("span", { class: "value" }, shown), copy(copied, what, parts.said)),
    ];
    return h("div", { class: "pay" },
      h("p", { class: "countdown", "data-order": o.id, "data-ends": d.ends }),
      view.account && view.account !== o.account && h("p", { class: "note" }, icon("info"),
        view.live ? "This order does not pay the account of the live bot." : "This order does not pay the account that you showed last."),
      h("dl", null,
        h("dt", null, "This order pays"),
        h("dd", null, h("span", { class: "value" }, h("code", null, o.account))),
        value("Send exactly", `${d.grouped} ${coin}`, d.amount, "the amount"),
        value(`To this address, on ${d.chain}`, h("code", null, d.address), d.address, "the address"),
        d.contract ? value(stranger ? `It calls itself ${d.symbol}. Its contract` : `The coin is ${d.symbol} with this contract`,
          h("code", null, d.contract), d.contract, "the contract") : null),
      h("ul", { class: "rules" }, d.rules.map((r) => h("li", null, r))),
      h("figure", { class: "qr" },
        svg("svg", { viewBox: `-4 -4 ${d.size + 8} ${d.size + 8}`, role: "img", "aria-label": "The address as a QR code", "shape-rendering": "crispEdges" },
          svg("rect", { x: -4, y: -4, width: d.size + 8, height: d.size + 8, fill: "#fff" }),
          svg("path", { d: d.qr, fill: "#000" })),
        h("figcaption", { class: "quiet" },
          `The code holds only the address. In your wallet, choose ${stranger ? "the coin with the contract above" : d.symbol} on ${d.chain} and type ${d.grouped}.`)));
  }

  // The form for a new order: the coin, the amount, what it would bring, and the decision.
  function form() {
    let found; // the coin of a pasted address
    let estimated; // the estimate that is on the screen
    let looked = 0;
    let quoted = 0;
    let timer;
    let lookup;
    const coin = h("select", { id: "drain-coin" }, h("option", { value: "" }, "Choose a coin"),
      view.chains.filter((c) => view.coins.some((x) => x.chain === c.id)).map((c) =>
        h("optgroup", { label: c.name }, view.coins.filter((x) => x.chain === c.id).map((x) =>
          h("option", { value: `${x.chain} ${x.address}` }, `${x.symbol}, ${x.name}, on ${c.name}`)))),
      h("option", { value: "other" }, "Another coin: paste its address"));
    const chain = h("select", { id: "drain-chain" }, view.chains.map((c) => h("option", { value: c.id }, c.name)));
    const address = h("input", { id: "drain-address", type: "text", autocomplete: "off", spellcheck: "false" });
    const stranger = h("div", { "aria-live": "polite" });
    const other = h("div", { hidden: true },
      h("label", { for: "drain-chain" }, "Chain"), chain,
      h("label", { for: "drain-address" }, "Address of the coin (its contract)"), address,
      stranger);
    const amountLabel = h("label", { for: "drain-amount" }, "How much of it?");
    const amount = h("input", { id: "drain-amount", type: "text", inputmode: "decimal", autocomplete: "off" });
    const estimate = h("div", { "aria-live": "polite" });
    const out = h("div", { "aria-live": "polite" });
    const flush = h("button", { type: "submit", class: "btn primary flush" }, "Flush it down the drain");
    const play = h("span", null, " This moves real money, also while the bot still trades with play money.");
    const paid = h("p", { class: "to" });
    const decide = h("div", { hidden: true },
      h("ul", { class: "facts" },
        h("li", null, "This sells the coin. You cannot undo it."),
        h("li", null, "The bot trades with the USDC, and it can lose it.", play),
        h("li", null, "Wagyu holds the coins during the swap and checks each deposit. It can hold or refuse one. Wagyu does not serve Cuba, Iran, North Korea, Crimea, Donetsk, Luhansk, Kherson or Zaporizhzhia, or anybody on a sanctions list. ",
          link(POLICY, "Wagyu's compliance policy")),
        h("li", null, "Wagyu sees your IP address, the wallet that pays and your Hyperliquid account.")),
      paid,
      h("p", { class: "quiet" }, "The next step shows where to send the coins. Nothing is sold until you send them."),
      h("div", { class: "buttons" }, flush));

    const request = () => {
      const value = coin.value === "other" ? found && `${found.chain} ${found.address}` : coin.value;
      if (!value || !amount.value.trim()) return null;
      const [on, at] = value.split(" ");
      return { chain: Number(on), address: at, amount: amount.value.trim() };
    };

    // A quote is asked for when the person has stopped typing.
    function quote(keep) {
      clearTimeout(timer);
      const n = ++quoted;
      estimated = null;
      decide.hidden = true;
      if (!keep) out.replaceChildren();
      const q = request();
      if (!q) return estimate.replaceChildren();
      estimate.replaceChildren(h("p", { class: "quiet" }, "Asking Wagyu what it brings\u2026"));
      timer = setTimeout(async () => {
        try {
          const e = await post("/api/drain/quote", q);
          if (!flow || n !== quoted) return;
          told(e);
        } catch (error) {
          if (flow && n === quoted) estimate.replaceChildren(failure(error.message), ...retry(error, () => quote()));
        }
      }, QUIET);
    }

    // A way on after a failure that passes: an amount that did not change asks nothing again.
    function retry(error, again) {
      if (error.status !== 0 && !/try again/i.test(error.message)) return [];
      return [h("div", { class: "buttons start" }, h("button", { type: "button", class: "btn", onclick: again }, "Try again"))];
    }

    function told(e) {
      estimated = e;
      const row = (label, value) => h("div", null, h("dt", null, label), h("dd", null, value));
      estimate.replaceChildren(
        h("dl", { class: "rows" },
          row("You send", `${e.amount} ${named(e.coin)} on ${e.chain}${e.usd ? `, worth about $${e.usd}` : ""}`),
          row("About this much arrives", `${e.usdc} USDC`),
          e.cost ? row("The swap costs about", `$${e.cost}, ${e.percent}%`) : ""),
        h("p", { class: "quiet" }, `The amount that arrives is an estimate that nobody guarantees. ${e.time}`),
        ...[e.dear, e.small].filter(Boolean).map((words) => h("p", { class: "note" }, icon("info"), words)),
        e.refuse ? failure(e.refuse) : "");
      decide.hidden = !!e.refuse;
      play.hidden = state()?.mode !== "paper";
      text(paid, `The USDC goes to ${e.account}.`);
    }

    // The words of the coin at a pasted address, so that the person can tell it is the one.
    function paste() {
      clearTimeout(lookup);
      const n = ++looked;
      found = null;
      stranger.replaceChildren();
      text(amountLabel, "How much of it?");
      quote();
      const at = address.value.trim();
      if (!at) return;
      lookup = setTimeout(async () => {
        try {
          const c = await post("/api/drain/coin", { chain: Number(chain.value), address: at });
          if (!flow || n !== looked) return;
          found = c;
          stranger.replaceChildren(h("p", { class: "note" }, icon("info"), c.listed
            ? `This is ${c.symbol}, ${c.name}, from the list.`
            : `It calls itself \u201c${c.name}\u201d (${c.symbol}). Anyone can give a coin any name, so check the address.`));
          text(amountLabel, `How much of ${named(c)}?`);
          quote();
        } catch (error) {
          if (flow && n === looked) stranger.replaceChildren(failure(error.message), ...retry(error, paste));
        }
      }, QUIET);
    }

    coin.addEventListener("change", () => {
      other.hidden = coin.value !== "other";
      const listed = view.coins.find((x) => `${x.chain} ${x.address}` === coin.value);
      text(amountLabel, listed ? `How much ${listed.symbol}?` : "How much of it?");
      if (coin.value === "other") paste();
      else quote();
    });
    chain.addEventListener("change", paste);
    address.addEventListener("input", paste);
    amount.addEventListener("input", quote);

    const el = h("form", {
      novalidate: true, class: "flushing", hidden: true, onsubmit: async (event) => {
        event.preventDefault();
        const q = request();
        if (!q || decide.hidden) return; // the Enter key, before there is anything to decide
        const mine = flow;
        flush.disabled = true;
        text(flush, "Asking Wagyu\u2026");
        out.replaceChildren();
        try {
          const answer = await post("/api/drain/order", { ...q, seenAccount: estimated.account, seenOut: estimated.out });
          if (flow !== mine) return;
          flow.another = false;
          flow.made = answer.orders[0]?.id;
          amount.value = "";
          quote();
          show(answer);
          turn();
          parts.newest.querySelector("h3")?.focus();
          parts.newest.scrollIntoView({ block: "nearest" });
        } catch (error) {
          if (flow !== mine) return;
          out.replaceChildren(failure(error.message));
          // What the bot would not order on has changed: it is shown again, under the reason.
          quote(true);
          refresh();
        } finally {
          flush.disabled = false;
          text(flush, "Flush it down the drain");
        }
      },
    },
    h("label", { for: "drain-coin" }, "Coin"), coin, other,
    amountLabel, amount, estimate, decide, out);
    // Enter in a field decides nothing: the last warnings and the button may still be below
    // the fold. It takes the person there.
    el.addEventListener("keydown", (e) => {
      if (e.key !== "Enter" || e.target.tagName !== "INPUT") return;
      e.preventDefault();
      if (!decide.hidden) flush.focus();
    });
    el.requote = () => quote(true); // why an order failed stays until the person types
    return el;
  }

  // The drain turns once when an order is made, where the person is then looking.
  function turn() {
    if (matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    parts.newest.querySelector(".drain-icon")?.animate([{ transform: "rotate(0)" }, { transform: "rotate(1turn)" }], { duration: 800, easing: "cubic-bezier(0.77, 0, 0.175, 1)" });
  }

  return {
    open,
    // With each state of the bot: the line at the top, the buttons, and the dialog.
    part(s) {
      const d = s.drain;
      $("swap-line").hidden = !d?.open || s.needs.some((n) => n.kind === "swap");
      if (d?.open) text($("swap-line-text"), d.kind ? monero.line(d) : AT[d.state] || "A swap is under way.");
      $("add-money").hidden = s.mode !== "live";
      $("your-swaps").hidden = !d;
      if (flow && d && d.rev !== seen) {
        seen = d.rev;
        refresh();
      }
    },
  };
}
