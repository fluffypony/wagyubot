// What a swap and an order of the Monero bridge show alike: the number for Wagyu's
// support, what to send and where, and the address for a refund.
import { h, svg, icon, text } from "./dom.js";
import { post } from "./api.js";
import { clock } from "./format.js";

const SUPPORT = "https://t.me/wagyu_support";

export const short = (a) => `${a.slice(0, 6)}\u2026${a.slice(-4)}`;
export const link = (href, words) => h("a", { href, target: "_blank", rel: "noopener noreferrer" }, words);
export const failure = (message) => h("p", { class: "error", role: "alert" }, icon("alert"), message);

/** A button that copies a value. said is the dialog's line for a screen reader. */
export function copy(value, what, said) {
  const button = h("button", { type: "button", class: "btn copy", "aria-label": `Copy ${what}` }, "Copy");
  button.addEventListener("click", async () => {
    const worked = await navigator.clipboard?.writeText(value).then(() => true, () => false);
    text(button, worked ? "Copied" : "Select it");
    text(said, worked ? `Copied ${what}.` : "Select it and copy it by hand.");
    setTimeout(() => text(button, "Copy"), 2000);
  });
  return button;
}

/** Wagyu's number of an order, which its support asks for. */
export function number(o, said) {
  if (!o.order) return null;
  return h("div", { class: "support" },
    h("p", { class: "quiet" }, "Order number ", h("code", null, o.order), " ", copy(o.order, "the order number", said)),
    o.support && h("p", null, link(SUPPORT, "Write to Wagyu support")));
}

/** What to send and where. The address is here only while something can be sent to it.
 * words is what the two kinds of order say differently: amount and qr, the labels of the
 * amount and of the code, and where they apply the coin's name, the account that is
 * paid, the label of the contract, a note above, more under the rules and a caption. */
export function pay(o, said, words) {
  const d = o.deposit;
  const value = (label, shown, copied, what) => [
    h("dt", null, label),
    h("dd", null, h("span", { class: "value" }, shown), copy(copied, what, said)),
  ];
  return h("div", { class: "pay" },
    h("p", { class: "countdown", "data-order": o.id, "data-ends": d.ends }),
    words.note,
    h("dl", null,
      words.account ? [h("dt", null, "This order pays"), h("dd", null, h("span", { class: "value" }, h("code", null, words.account)))] : null,
      value(words.amount, `${d.grouped} ${words.coin || d.symbol}`, d.amount, "the amount"),
      value(`To this address, on ${d.chain}`, h("code", null, d.address), d.address, "the address"),
      d.contract ? value(words.contract, h("code", null, d.contract), d.contract, "the contract") : null),
    h("ul", { class: "rules" }, d.rules.map((r) => h("li", null, r))),
    words.more,
    h("figure", { class: "qr" },
      svg("svg", { viewBox: `-4 -4 ${d.size + 8} ${d.size + 8}`, role: "img", "aria-label": words.qr, "shape-rendering": "crispEdges" },
        svg("rect", { x: -4, y: -4, width: d.size + 8, height: d.size + 8, fill: "#fff" }),
        svg("path", { d: d.qr, fill: "#000" })),
      h("figcaption", { class: "quiet" }, words.caption || words.qr)));
}

/** What to do with the first order of a kind, as nobody can take one back. */
export const firstTime = (orders, kind, words) =>
  (orders.some((o) => o.kind === kind && o.state === "completed") ? "" : h("p", { class: "note" }, icon("info"), `The first time, ${words} has arrived.`));

/** Hides what says where to send, once the dialog knows of news that it does not show
 * yet: an address may have been withdrawn. After a moment only, so that nothing flickers
 * when the answer comes as it should. */
export function veil(body) {
  let timer;
  return {
    drop() {
      timer ||= setTimeout(() => body.classList.add("stale"), 300);
    },
    lift() {
      clearTimeout(timer);
      timer = undefined;
      body.classList.remove("stale");
    },
  };
}

/** What stands in the place of an order that the veil hides. */
export const stale = () => h("p", { class: "note veil-note" }, icon("info"), "This may be out of date. Send nothing until the bot shows the order again.");

/** Enter in a field decides nothing: the warnings and the button may still be below the
 * fold. It takes the person to the button, once that is there. */
export function enterMoves(form, button) {
  form.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.target.tagName !== "INPUT") return;
    e.preventDefault();
    if (!button.closest("[hidden]")) button.focus();
  });
  return form;
}

/** Takes the address away once the time to send is over. sent is what is sent, and it
 * names it again. */
export function late(o, sent, it, next = "make a new order") {
  delete o.deposit;
  o.title = "Too late to send to this address";
  o.text = [`If you have not sent the ${sent}, ${next}.`, `If you sent ${it}, do not send again.`];
  o.support = true;
}

/** Says for how long each address in body may be paid, and calls ended with the number of
 * an order when its time is over. */
export function countdown(body, ended) {
  for (const el of body.querySelectorAll("[data-until]")) {
    const left = Math.min(el.dataset.until - performance.now(), el.dataset.wall - Date.now()) / 1000;
    if (left <= 0) {
      el.removeAttribute("data-until"); // once
      ended(el.dataset.order);
      continue;
    }
    if (!el.dataset.ends) {
      // The time to sign, which is short.
      const seconds = Math.ceil(left);
      text(el, `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")} left to sign. After that nothing is sent, and the orders come back.`);
      continue;
    }
    const minutes = Math.floor(left / 60);
    const rest = minutes < 1 ? "less than a minute" : `${minutes} minute${minutes === 1 ? "" : "s"}`;
    const ends = Number(el.dataset.ends);
    text(el, `Send before ${clock(ends - 15 * 60 * 1000)}, in ${rest}. The order ends at ${clock(ends)}; a deposit that arrives after that needs Wagyu's support.`);
  }
}

/** The bot counts the seconds left, and only what passes here is counted on top: by the
 * page's own count, and by the wall clock, which also runs while the computer sleeps. */
export function setEnds(body, orders) {
  for (const o of orders) {
    const left = o.deposit?.left ?? o.sign?.left;
    const el = left !== undefined && body.querySelector(`[data-order="${o.id}"]`);
    if (!el) continue;
    el.dataset.until = performance.now() + left * 1000;
    el.dataset.wall = Date.now() + left * 1000;
  }
}

/** A key that changes when an order says something else, not as its seconds pass, so that
 * a card does not take the keyboard away for nothing. */
export const unchanging = (value) => JSON.stringify(value, (name, v) => (name === "left" ? undefined : v));

/** The form for the address that Wagyu asks for, to send a deposit back to. */
export function refund(o, flow, current, show) {
  const id = `refund-${o.id}`;
  const out = h("div", { "aria-live": "polite" });
  const input = h("input", {
    id, type: "text", autocomplete: "off", spellcheck: "false", value: flow.refunds[o.id] || "", oninput: (e) => {
      flow.refunds[o.id] = e.target.value;
      out.replaceChildren(); // what was wrong with the address may be right now
    },
  });
  const save = h("button", { type: "submit", class: "btn primary" }, "Save the refund address");
  // Wagyu saves it only once.
  return enterMoves(h("form", {
    novalidate: true, class: "refund", onsubmit: async (e) => {
      e.preventDefault();
      save.disabled = true;
      out.replaceChildren();
      try {
        const answer = await post("/api/drain/refund", { id: o.id, address: input.value.trim() });
        if (current()) show(answer);
      } catch (error) {
        if (!current()) return;
        out.replaceChildren(failure(error.message));
        save.disabled = false;
      }
    },
  },
  h("label", { for: id }, `Your address on ${o.refund}`), input,
  h("p", { class: "quiet" }, "Check every character before you save it."),
  out, h("div", { class: "buttons" }, save)), save);
}
