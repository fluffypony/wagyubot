// HXMR's market as WagyuBot sees it, read straight from Hyperliquid by this browser.
// The numbers follow internal/market and internal/strategy of the program.

const HTTP = "https://api.hyperliquid.xyz/info";
const WS = "wss://api.hyperliquid.xyz/ws";
const HXMR = "@1193";
const XMR = "XMR";
const HOUR = 3_600_000;

// Fees of a new account in bps, and what a hedge loses to the spread.
const MAKER = 4;
const HEDGE = 4.5 + 1;
// How a budget of $1,000 trades at steady risk, distances in swings.
const CLIP = 150;
const EDGE = 3.5;
const STEP = 3;
const GIVE = 10;

// How long the usual premium is remembered.
const MEMORY = 6 * HOUR;

const half = (dt, life) => 1 - 2 ** (-dt / life);

async function info(body) {
  const r = await fetch(HTTP, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  if (!r.ok) throw new Error(`HTTP ${r.status}`);
  return r.json();
}

const sides = (b) => {
  const [bids, asks] = b.levels.map((l) => l.map((o) => [+o.px, +o.sz]));
  return { bids, asks };
};

export class Market extends EventTarget {
  book = null; // {bids: [[px, sz]], asks}
  bookAt = 0;
  deep = false; // somebody looks at the whole book
  trades = []; // newest last
  volume = 0;
  slow = 0; // usual premium of HXMR over Monero, bps
  swing = 0; // how much it moves in a minute, bps
  failed = false;
  #coarse = []; // the same book in steps of 0.1 and of 1 dollar, which reach further
  #coarseAt = 0;
  #xmr = 0;
  #fast = null;
  #fastAt = 0;
  #wait = 1000;

  start() {
    this.#learn().catch(() => setTimeout(() => this.#learn().catch(() => (this.failed = true)), 5000));
    this.#connect();
    this.#read();
  }

  /** Learns the usual premium and its swing from the candles of the last day. */
  async #learn() {
    const now = Date.now();
    const candles = async (interval, hours) => {
      const get = (coin) => info({ type: "candleSnapshot", req: { coin, interval, startTime: now - hours * HOUR, endTime: now } });
      const [spot, perp] = await Promise.all([get(HXMR), get(XMR)]);
      const price = new Map(perp.map((c) => [c.t, +c.c]));
      return spot.filter((c) => +c.v && price.has(c.t)).map((c) => ({ t: c.t, premium: (c.c / price.get(c.t) - 1) * 1e4 }));
    };
    const [day, hours] = await Promise.all([candles("5m", 24), candles("1m", 8)]);
    let slow = day[0].premium;
    for (let i = 1; i < day.length; i++) slow += (day[i].premium - slow) * half(day[i].t - day[i - 1].t, MEMORY);
    let fast = hours[0].premium;
    let variance = 0;
    for (let i = 1; i < hours.length; i++) {
      const minutes = (hours[i].t - hours[i - 1].t) / 60_000;
      const next = fast + (hours[i].premium - fast) / 2;
      variance += ((next - fast) ** 2 / minutes - variance) * Math.max(1 / i, half(minutes, 180));
      fast = next;
    }
    this.slow = slow;
    // Candles close at a buyer's or a seller's price, and that jump looks like movement.
    this.swing = Math.max(0.7 * Math.sqrt(variance), 1.5);
  }

  #connect() {
    const ws = new WebSocket(WS);
    let ping;
    ws.onopen = () => {
      for (const s of [{ type: "trades", coin: HXMR }, { type: "bbo", coin: XMR }, { type: "activeAssetCtx", coin: HXMR }]) ws.send(JSON.stringify({ method: "subscribe", subscription: s }));
      ping = setInterval(() => ws.send('{"method":"ping"}'), 30_000);
    };
    ws.onmessage = ({ data }) => {
      const m = JSON.parse(data);
      this.#wait = 1000;
      if (m.channel === "trades") this.#traded(m.data);
      else if (m.channel === "bbo" && m.data.bbo[0] && m.data.bbo[1]) this.#xmr = (+m.data.bbo[0].px + +m.data.bbo[1].px) / 2;
      else if (m.channel === "activeSpotAssetCtx") this.volume = +m.data.ctx.dayNtlVlm;
    };
    ws.onclose = () => {
      clearInterval(ping);
      setTimeout(() => this.#connect(), this.#wait * (1 + Math.random()));
      this.#wait = Math.min(2 * this.#wait, 60_000);
    };
  }

  #traded(list) {
    const known = new Set(this.trades.map((t) => t.id));
    const fresh = list
      .filter((t) => t.coin === HXMR && !known.has(t.tid))
      .map((t) => ({ id: t.tid, time: t.time, px: +t.px, sz: +t.sz, usd: t.px * t.sz, side: t.side === "B" ? "buy" : "sell" }))
      .sort((a, b) => a.time - b.time);
    if (!fresh.length) return;
    this.trades = [...this.trades, ...fresh].slice(-100);
    this.dispatchEvent(new CustomEvent("trades", { detail: fresh }));
  }

  /** Reads the book again and again: often while somebody looks at it. */
  async #read() {
    if (!document.hidden) {
      try {
        const [b, x] = await Promise.all([info({ type: "l2Book", coin: HXMR }), this.#xmr ? null : info({ type: "l2Book", coin: XMR })]);
        if (x) this.#xmr ||= (+x.levels[0][0].px + +x.levels[1][0].px) / 2;
        this.book = sides(b);
        this.bookAt = Date.now();
        if (this.deep && this.bookAt - this.#coarseAt > 12_000) {
          this.#coarse = (await Promise.all([4, 3].map((nSigFigs) => info({ type: "l2Book", coin: HXMR, nSigFigs })))).map(sides);
          this.#coarseAt = this.bookAt;
        }
        this.failed = false;
        this.#measure();
      } catch {
        this.failed = !this.book;
      }
    }
    setTimeout(() => this.#read(), this.deep ? 2500 : 10_000);
  }

  /** Compares the middle of the book, for an order of $300, with Monero. */
  #measure() {
    if (!this.#xmr) return;
    const take = (levels) => {
      let left = 300 / this.#xmr;
      let cost = 0;
      let got = 0;
      for (const [px, sz] of levels) {
        const n = Math.min(left, sz);
        cost += n * px;
        got += n;
        left -= n;
        if (left <= 0) break;
      }
      return cost / got;
    };
    const premium = ((take(this.book.bids) + take(this.book.asks)) / 2 / this.#xmr - 1) * 1e4;
    const now = Date.now();
    const dt = now - this.#fastAt;
    if (this.#fast === null) this.#fast = premium;
    else {
      if (this.swing) this.slow += (this.#fast - this.slow) * half(dt, MEMORY);
      this.#fast += (premium - this.#fast) * half(dt, 60_000);
    }
    this.#fastAt = now;
  }

  /** What one could trade up to each price, in dollars: [[price, sum]], best first. */
  depth(side) {
    const out = [];
    for (const book of [this.book, ...this.#coarse]) {
      const end = out.at(-1);
      let sum = 0;
      for (const [px, sz] of book[side]) {
        sum += px * sz;
        if (!end || (side === "bids" ? px < end[0] : px > end[0])) out.push([px, Math.max(sum, end?.[1] ?? 0)]);
      }
    }
    return out;
  }

  /** Where the bot's orders would stand now if it held half of the HXMR it may. */
  quotes() {
    if (!this.book || this.#fast === null || !this.swing) return null;
    const xmr = this.#xmr;
    const fair = xmr * (1 + this.slow / 1e4);
    const far = MAKER + HEDGE + EDGE * this.swing;
    const side = (sign) =>
      [0, 1].map((i) => {
        const px = this.#place(sign, xmr * (1 + (this.slow - sign * (far + i * STEP * this.swing)) / 1e4));
        return { px, usd: CLIP, away: Math.abs(px / fair - 1) * 1e4 };
      });
    const [bids, asks] = [side(1), side(-1)];
    const coins = CLIP / bids[0].px;
    const fees = (coins * (MAKER * (bids[0].px + asks[0].px) + 2 * HEDGE * xmr)) / 1e4;
    return { fair, premium: this.#fast, half: far, bids, asks, fees, net: coins * (asks[0].px - bids[0].px) - fees };
  }

  /** Just in front of the next order further out, but never more generous than worst. */
  #place(sign, worst) {
    const [own, other] = sign > 0 ? [this.book.bids, this.book.asks] : [this.book.asks, this.book.bids];
    if (sign * (worst - other[0][0]) >= 0) worst = other[0][0] - sign * 0.01;
    let px = worst * (1 - (sign * GIVE) / 1e4);
    const next = own.find(([p]) => sign * (p - worst) <= 0);
    if (next && sign * (next[0] + sign * 0.01 - px) > 0) px = next[0] + sign * 0.01;
    if (sign * (px - worst) > 0) px = worst;
    return (sign > 0 ? Math.floor(px * 100 + 1e-6) : Math.ceil(px * 100 - 1e-6)) / 100;
  }
}
