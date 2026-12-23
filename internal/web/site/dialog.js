// The small dialog that asks one thing, and the line that says how something went.
import { $, h } from "./dom.js";

/**
 * Asks and resolves with the value of the button, or "" when the dialog was closed.
 * buttons are [value, label, class].
 */
export function ask(title, body, buttons) {
  const dialog = $("ask");
  $("ask-title").textContent = title;
  $("ask-body").replaceChildren(...[body].flat().map((b) => (typeof b === "string" ? h("p", null, b) : b)));
  $("ask-buttons").replaceChildren(
    ...buttons.map(([value, label, cls]) => h("button", { class: `btn ${cls || ""}`, value }, label)),
    h("button", { class: "btn quiet-btn", value: "", autofocus: true }, "Cancel"),
  );
  dialog.returnValue = "";
  dialog.showModal();
  return new Promise((done) => dialog.addEventListener("close", () => done(dialog.returnValue), { once: true }));
}

let timer;
export function toast(message, bad = false) {
  const el = $("toast");
  el.textContent = message;
  el.classList.toggle("bad", bad);
  el.classList.add("on");
  clearTimeout(timer);
  timer = setTimeout(() => el.classList.remove("on"), bad ? 9000 : 4000);
}

/** Runs a command, keeps its button from being pressed twice, and says what went wrong. */
export async function run(button, command) {
  const held = button && document.activeElement === button;
  const home = button?.closest("section");
  if (button) button.disabled = true;
  try {
    return await command();
  } catch (error) {
    toast(error.message, true);
  } finally {
    if (button) button.disabled = false;
    if (held) giveBack(button, home);
  }
}

// A button that is off loses the focus. It gets it back, or else its section does
// when the command took the button away.
function giveBack(button, home) {
  // A closed dialog can hold it for as long as it takes to fade.
  const on = document.activeElement;
  if (on !== document.body && !on.closest("dialog:not([open])")) return;
  const to = [button, home, $("power")].find((el) => el?.isConnected && el.getClientRects().length);
  if (!to) return;
  if (to === home) to.tabIndex = -1;
  to.focus({ preventScroll: true });
}
