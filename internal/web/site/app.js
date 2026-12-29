// The dashboard. The bot sends its whole state every second; each part of the page
// takes what it shows from it and touches the page only when that changed.
import { $, text } from "./dom.js";
import { get, follow, signIn } from "./api.js";
import { span } from "./format.js";
import { hero, power } from "./hero.js";
import { sheet } from "./sheet.js";
import { history } from "./history.js";
import { book } from "./book.js";
import { balance } from "./balance.js";
import { news } from "./news.js";
import { settings } from "./settings.js";
import { holds } from "./holds.js";
import { ladder } from "./ladder.js";
import { record } from "./record.js";
import { golive } from "./golive.js";
import { drain } from "./drain.js";
import { monero } from "./monero.js";

let state; // the last one that arrived
let received = 0; // when it did, by this computer's clock
let back = 0; // when the tab was last brought to the front
let stream; // ends the open stream
let again; // the timer for the next try
let retry = 1000;

const coins = monero(() => state, () => swaps);
const swaps = drain(() => state, coins);
const live = golive(() => state, swaps);
const parts = [hero(live), power(), sheet(), history(), book(), balance(), news(), settings(live), holds(live, swaps, coins), ladder(), record(), swaps.part, coins.part];

function show(next) {
  state = next;
  received = Date.now();
  retry = 1000;
  document.body.classList.remove("loading", "stale");
  $("stale").hidden = true;
  for (const part of parts) part(state);
  text($("version"), `WagyuBot ${state.version}. `);
  text($("age"), "Data is live.");
}

// Commands answer with the new state; show it at once.
addEventListener("bot-state", (e) => show(e.detail));

const locked = () => document.body.classList.contains("locked");

// A browser allows six connections to one server, and each stream holds one, so only
// a tab that is in sight keeps one. Six open tabs would else block every button.
function disconnect() {
  stream?.abort();
  clearTimeout(again);
}

function connect() {
  disconnect();
  if (document.hidden || locked()) return;
  const mine = (stream = new AbortController());
  follow(show, mine.signal).catch(() => {}).then(() => mine.signal.aborted || lost());
}

// The stream tells nothing about why it ended, so ask once more the ordinary way. A
// session that the bot has forgotten locks the page.
async function lost() {
  await get("/api/state").catch(() => {});
  if (locked()) return;
  clearTimeout(again);
  again = setTimeout(connect, retry);
  retry = Math.min(retry * 2, 10000);
}

function lock() {
  document.body.classList.add("locked");
  disconnect();
  $("locked").hidden = false;
  for (const dialog of document.querySelectorAll("dialog[open]")) dialog.remove();
}
addEventListener("signed-out", lock);

document.addEventListener("visibilitychange", () => {
  if (document.hidden) return disconnect();
  back = Date.now();
  connect();
});

// Another tab signed in, or a new link was opened in this one.
addEventListener("storage", (e) => e.newValue && locked() && location.reload());
addEventListener("hashchange", () => signIn().then((had) => had && location.reload()));

// A state arrives every second, so a longer silence means that what is shown is old.
// A tab that was just brought back gets a moment to hear from the bot.
setInterval(() => {
  const now = Date.now();
  const age = now - received;
  if (!state || document.hidden || locked() || age < 5000 || now - back < 5000) return;
  document.body.classList.add("stale");
  $("stale").hidden = false;
  text($("stale"), `No connection to the bot. This is what it said ${span(age)} ago. Trying again.`);
  text($("age"), `Data is ${span(age)} old.`);
}, 1000);

signIn()
  .catch(() => {}) // without a session the bot refuses, and the page says what to do
  .then(() => get("/api/state"))
  .then(show, () => text($("headline"), "The bot does not answer yet. Trying again."))
  .finally(connect);
