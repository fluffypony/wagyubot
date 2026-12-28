// Numbers and times as a person reads them. Times are in the reader's zone.

const dollars = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });
const whole = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD", maximumFractionDigits: 0 });
const clockTime = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit" });
const dayMonth = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short" });

/** $1,234.56 */
export const money = (x) => dollars.format(Math.abs(x) < 0.005 ? 0 : x);

/** $1,235, or $2.50 when the amount is small and not round */
export const round = (x) => (Math.abs(x) < 100 && !Number.isInteger(x) ? money(x) : whole.format(x));

/** +$14.82, −$3.10, $0.00 */
export function signed(x) {
  if (Math.abs(x) < 0.005) return dollars.format(0);
  return (x > 0 ? "+" : "\u2212") + dollars.format(Math.abs(x));
}

/** +0.4%, −8.4%, 0.0% */
export function change(x) {
  const p = Math.round(x * 1000) / 10;
  return (p > 0 ? "+" : p < 0 ? "\u2212" : "") + Math.abs(p).toFixed(1) + "%";
}

/** The class that colours a result: losses stand out, gains are plain ink. */
export const tone = (x) => (x <= -0.005 ? "loss" : "");

export const coins = (x, most = 4) => x.toLocaleString("en-US", { maximumFractionDigits: most });
export const bps = (x) => `${Math.round(x)} bps`;
export const clock = (t) => clockTime.format(t);
export const date = (t) => dayMonth.format(t);

/** 16:54 today, 12 Dec, 16:54 before, 12 Dec 2025 in another year. */
export function when(t) {
  const then = new Date(t);
  const now = new Date();
  if (then.toDateString() === now.toDateString()) return clock(t);
  return then.getFullYear() === now.getFullYear() ? `${date(t)}, ${clock(t)}` : `${date(t)} ${then.getFullYear()}`;
}

/** "a moment", "5 minutes", "3 hours", "2 days" */
export function span(ms) {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 10) return "a moment";
  const say = (n, unit) => `${n} ${unit}${n === 1 ? "" : "s"}`;
  if (s < 90) return say(s, "second");
  if (s < 5400) return say(Math.round(s / 60), "minute");
  if (s < 129600) return say(Math.round(s / 3600), "hour");
  return say(Math.round(s / 86400), "day");
}
