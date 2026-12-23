// The bot's local API.

export class Refusal extends Error {
  constructor(message, status, confirm) {
    super(message);
    this.status = status;
    this.confirm = confirm;
  }
}

async function call(path, options) {
  let response;
  try {
    response = await fetch(path, { ...options, signal: AbortSignal.timeout(options?.method ? 60000 : 15000) });
  } catch {
    throw new Refusal("The bot does not answer. Check that it still runs.", 0);
  }
  const body = await response.json().catch(() => null);
  if (!response.ok) throw new Refusal(sentence(body?.error || `The bot answered ${response.status}.`), response.status, body?.confirm);
  return body;
}

export const get = (path) => call(path);
export const post = (path, body = {}) =>
  call(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });

// The bot's errors begin in small letters, as Go errors do.
const sentence = (s) => s[0].toUpperCase() + s.slice(1) + (/[.!?]$/.test(s) ? "" : ".");
