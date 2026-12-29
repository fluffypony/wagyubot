// What the settings mean. The bot enforces them; the page only says what they are.
// A test in cmd/demo fails when these numbers differ from the Go code.

export const MIN_BUDGET = 100;
export const MAX_BUDGET = 25000;

// Shares of the budget: the most HXMR it may hold, and the two loss limits.
export const RISK = {
  calm: { cap: 0.25, day: 0.01, total: 0.03 },
  steady: { cap: 0.4, day: 0.02, total: 0.06 },
  bold: { cap: 0.6, day: 0.04, total: 0.12 },
};

export const RISK_NAMES = { calm: "Calm", steady: "Steady", bold: "Bold" };

// One sentence for each row of the reactions table in the bot. Two publishers have to
// report the news before any of it happens; index.html says so.
export const NEWS = {
  off: ["Off", "Reads no news. The rules on prices and on Wagyu's accounts still work."],
  guard: ["Guard", "Critical news takes the orders down for an hour."],
  balanced: ["Balanced", "Serious news also stops buying for an hour."],
  fast: ["Fast", "News worth knowing also makes it trade carefully for half an hour."],
};
