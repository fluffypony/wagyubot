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
  if (button) button.disabled = true;
  try {
    return await command();
  } catch (error) {
    toast(error.message, true);
  } finally {
    if (button) button.disabled = false;
  }
}
