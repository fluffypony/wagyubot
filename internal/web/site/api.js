// The bot's local API.
//
// The page shows who it is with a session that it keeps in localStorage, which is
// separate for each port. A cookie is not: every server on this computer would get it.

const SESSION = "session";

const who = (session) => (session ? { Authorization: `Bearer ${session}` } : {});

/**
 * Turns the one-time code of the address into a session. The code goes out of the
 * address first. Resolves to whether there was one.
 */
export async function signIn() {
  const code = new URLSearchParams(location.hash.slice(1)).get("code");
  if (!code) return false;
  history.replaceState(null, "", location.pathname + location.search);
  const response = await fetch("/api/session", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ code }), signal: AbortSignal.timeout(15000),
  });
  if (response.ok) localStorage.setItem(SESSION, (await response.json()).session);
  return true;
}

// The bot knows this session no longer. Another tab may have a newer one by now.
function refused(session) {
  if (localStorage.getItem(SESSION) !== session) return;
  localStorage.removeItem(SESSION);
  dispatchEvent(new Event("signed-out"));
}

export class Refusal extends Error {
  constructor(message, status, confirm) {
    super(message);
    this.status = status;
    this.confirm = confirm;
  }
}

async function call(path, options) {
  const session = localStorage.getItem(SESSION);
  let response;
  try {
    response = await fetch(path, { ...options, headers: { ...options?.headers, ...who(session) }, signal: AbortSignal.timeout(options?.method ? 60000 : 15000) });
  } catch {
    throw new Refusal("The bot does not answer. Check that it still runs.", 0);
  }
  if (response.status === 401) refused(session);
  const body = await response.json().catch(() => null);
  if (!response.ok) throw new Refusal(sentence(body?.error || `The bot answered ${response.status}.`), response.status, body?.confirm);
  return body;
}

/**
 * Gives each state of the bot to show, until the stream ends or signal is aborted.
 * EventSource cannot send who we are, so the events are read here.
 */
export async function follow(show, signal) {
  const session = localStorage.getItem(SESSION);
  // Past the cache: Firefox lets one tab after another have an address that never
  // ends, so that the second tab would wait for the first one.
  const response = await fetch("/api/stream", { headers: who(session), signal, cache: "no-store" });
  if (response.status === 401) refused(session);
  if (!response.ok) return;
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
  let rest = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    // An event is a line of data and then an empty one. The last may not be whole.
    const events = (rest + value).split("\n\n");
    rest = events.pop();
    for (const event of events) if (event.startsWith("data: ")) show(JSON.parse(event.slice(6)));
  }
}

export const get = (path) => call(path);
export const post = (path, body = {}) =>
  call(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });

// The bot's errors begin in small letters, as Go errors do.
const sentence = (s) => s[0].toUpperCase() + s.slice(1) + (/[.!?]$/.test(s) ? "" : ".");
