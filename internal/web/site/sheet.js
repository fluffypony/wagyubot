// The user's own ink: every HXMR trade of theirs drops into their sheet.
import { $ } from "./dom.js";
import { get } from "./api.js";
import { Marble, dropSize, lines, pour } from "./brand/marble.js";

const HXMR = "@1193";

export function sheet() {
  const canvas = $("ink");
  const marble = new Marble(canvas);
  let book = ""; // whose trades are on the sheet
  let seen = 0; // newest fill that fell
  let count = -1;
  let busy = false;
  let pouring = Promise.resolve();

  // The same trade always falls in the same place.
  const place = (id) => ({ x: (0.34 + 0.32 * scatter(id, 1)) * marble.width, y: (0.36 + 0.28 * scatter(id, 2)) * marble.height });
  // Small accounts trade small sums, so a drop is drawn as if the trade were twice as
  // large, or little would show.
  const trade = (f) => ({ usd: 2 * f.px * f.sz, side: f.side > 0 ? "buy" : "sell", id: f.id });

  const fall = (t, breath) => marble.drop({ ...place(t.id), size: dropSize(t.usd, marble.width), side: t.side, rings: lines(t.usd), breath });

  drag(canvas, marble);

  async function update(state) {
    const fills = await get("/api/fills?n=120");
    const mine = fills.filter((f) => f.coin === HXMR && f.mode === state.mode && f.time >= state.since);
    const fresh = mine.filter((f) => f.id > seen).slice(0, 32).reverse().map(trade);
    const first = seen === 0;
    if (mine.length) seen = mine[0].id;
    $("ink-empty").hidden = mine.length > 0;
    $("ink-key").hidden = mine.length === 0;
    canvas.setAttribute("aria-label", mine.length ? `Ink sheet. Each drop is one of your last ${Math.min(mine.length, 40)} trades. The table of trades below lists them.` : "Ink sheet, still blank.");
    if (first) {
      let i = 0;
      // Without motion the water moves all at once, so move it far less than pour does.
      if (marble.calm.matches) for (const t of fresh) fall(t, 0.3);
      else pouring = pour(marble, fresh, () => place(fresh[i++].id), { every: 60 });
      return;
    }
    await pouring;
    for (const t of fresh) fall(t, 1);
  }

  return (state) => {
    const key = `${state.mode} ${state.since}`;
    if (key !== book) {
      book = key;
      seen = 0;
      count = -1;
      marble.rings = [];
      marble.growing = [];
      marble.draw();
    }
    const total = state.money.fills;
    if (total === count || busy) return;
    busy = true;
    update(state).then(() => (count = total), () => {}).finally(() => (busy = false));
  };
}

// A number from 0 to 1 that looks random and is the same every time.
function scatter(id, salt) {
  let x = Math.imul(id ^ (salt * 0x5bd1e995), 0x2545f491);
  x = Math.imul(x ^ (x >>> 15), 0x2c1b3c6d);
  return ((x ^ (x >>> 13)) >>> 0) / 4294967296;
}

// Dragging combs the ink; a click does nothing.
function drag(canvas, marble) {
  let last;
  canvas.addEventListener("pointerdown", (e) => {
    if (e.button !== 0 || marble.calm.matches) return;
    canvas.setPointerCapture(e.pointerId);
    last = [e.offsetX, e.offsetY];
  });
  canvas.addEventListener("pointermove", (e) => {
    if (!last) return;
    marble.comb(e.offsetX, e.offsetY, e.offsetX - last[0], e.offsetY - last[1]);
    last = [e.offsetX, e.offsetY];
  });
  for (const type of ["pointerup", "pointercancel"]) canvas.addEventListener(type, () => (last = undefined));
}
