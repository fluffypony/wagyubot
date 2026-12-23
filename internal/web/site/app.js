// The dashboard. The bot sends its whole state every second; each part of the page
// takes what it shows from it and touches the page only when that changed.
import { $, text } from "./dom.js";
import { get } from "./api.js";
import { span } from "./format.js";
import { hero, power } from "./hero.js";
import { sheet } from "./sheet.js";
import { history } from "./history.js";
import { book } from "./book.js";
import { balance } from "./balance.js";
import { settings } from "./settings.js";
import { holds } from "./holds.js";
import { ladder } from "./ladder.js";
import { record } from "./record.js";
import { golive } from "./golive.js";

let state; // the last one that arrived
let received = 0; // when it did, by this computer's clock
let stream;
let retry = 1000;

const live = golive(() => state);
const parts = [hero(live), power(), sheet(), history(), book(), balance(), settings(live), holds(live), ladder(), record()];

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

function connect() {
  stream?.close();
  stream = new EventSource("/api/stream");
  stream.onmessage = (e) => show(JSON.parse(e.data));
  stream.onerror = () => {
    stream.close();
    lost();
  };
}

// The stream tells nothing about why it ended, so ask once more the ordinary way.
async function lost() {
  try {
    await get("/api/state");
  } catch (error) {
    if (error.status === 401) return lock();
  }
  setTimeout(connect, retry);
  retry = Math.min(retry * 2, 10000);
}

function lock() {
  stream?.close();
  document.body.classList.add("locked");
  $("locked").hidden = false;
  for (const dialog of document.querySelectorAll("dialog[open]")) dialog.remove();
}

// A state arrives every second, so a longer silence means that what is shown is old.
setInterval(() => {
  const age = Date.now() - received;
  if (!state || age < 5000 || document.body.classList.contains("locked")) return;
  document.body.classList.add("stale");
  $("stale").hidden = false;
  text($("stale"), `No connection to the bot. This is what it said ${span(age)} ago. Trying again.`);
  text($("age"), `Data is ${span(age)} old.`);
}, 1000);

get("/api/state").then(show, (error) => {
  if (error.status === 401) lock();
  else text($("headline"), "The bot does not answer yet. Trying again.");
}).finally(() => {
  if (!document.body.classList.contains("locked")) connect();
});
