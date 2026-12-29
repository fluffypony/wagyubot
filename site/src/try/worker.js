// The bot, in a thread of its own: the engine of cmd/web as WebAssembly. It plays the
// recorded day as fast as it can, or trades on paper on Hyperliquid's live market.
importScripts("wasm_exec.js");

const HTTP = "https://api.hyperliquid.xyz/info";
const WS = "wss://api.hyperliquid.xyz/ws";

const bot = (async () => {
  const go = new Go();
  const { instance } = await WebAssembly.instantiateStreaming(fetch("try.wasm"), go.importObject);
  go.run(instance);
  return self.wagyubot;
})();
bot.then(
  () => postMessage({ type: "ready" }),
  (e) => postMessage({ type: "error", what: "load", message: String(e) }),
);

let day; // the recorded day, fetched once
let current = 0; // the replay that is wanted

// Gives the messages that came in meanwhile their turn.
const turn = () =>
  new Promise((done) => {
    const c = new MessageChannel();
    c.port1.onmessage = done;
    c.port2.postMessage(0);
  });

function send(type, id, out, more) {
  const frames = new Float64Array(out.frames.buffer);
  postMessage({ type, id, frames, events: JSON.parse(out.events) ?? [], ...more }, [frames.buffer]);
}

async function replay({ id, budget, risk }) {
  const b = await bot;
  day ??= (async () => {
    const r = await fetch("day.bin");
    if (!r.ok) throw new Error(`HTTP ${r.status}`);
    const wrong = b.tape(new Uint8Array(await r.arrayBuffer()));
    if (wrong) throw new Error(wrong);
  })();
  try {
    await day;
  } catch (e) {
    day = undefined;
    throw e;
  }
  if (id !== current) return;
  b.replay(budget, risk);
  for (let done = false; !done && id === current; await turn()) {
    const out = b.step(1800);
    done = out.done;
    send("chunk", id, out, { at: out.at, from: out.from, mark: out.mark, to: out.to, done, summary: JSON.parse(out.summary) });
  }
}

/* Live */

async function candles(coin) {
  const end = Date.now();
  const r = await fetch(HTTP, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ type: "candleSnapshot", req: { coin, interval: "1m", startTime: end - 48 * 3_600_000, endTime: end } }),
    signal: AbortSignal.timeout(20_000),
  });
  if (!r.ok) throw new Error(`HTTP ${r.status}`);
  return JSON.stringify({ coin, candles: await r.json() });
}

async function live({ budget, risk }) {
  const b = await bot;
  b.live(budget, risk);
  try {
    for (const coin of ["@1193", "XMR"]) b.take("hl.candles", await candles(coin), Date.now());
  } catch (e) {
    postMessage({ type: "error", what: "exchange", message: String(e) });
    return;
  }
  const link = (up) => b.take("link", JSON.stringify({ feed: "hyperliquid", up }), Date.now());
  const subscriptions = JSON.parse(b.subscriptions());
  let ws;
  let wait = 1000;
  let heard = 0;
  let again;
  function connect() {
    heard = Date.now();
    ws = new WebSocket(WS);
    ws.onopen = () => {
      for (const s of subscriptions) ws.send(JSON.stringify(s));
      link(true);
    };
    ws.onmessage = (e) => {
      heard = Date.now();
      wait = 1000;
      b.message(e.data, heard);
    };
    ws.onclose = () => lost();
  }
  // Without the books nothing may be quoted: the engine hears that the link is down,
  // and takes its orders back.
  function lost() {
    ws.onclose = ws.onmessage = ws.onopen = null;
    ws.close();
    link(false);
    clearTimeout(again);
    again = setTimeout(connect, wait);
    wait = Math.min(2 * wait, 60_000);
  }
  connect();
  let n = 0;
  let last = Date.now();
  let begun = last; // 0 once the first books are here
  setInterval(() => {
    const now = Date.now();
    // A tab that slept has missed the market. What it kept is old.
    const slept = now - last > 10_000;
    last = now;
    if (slept) heard = now;
    if (slept && begun) begun = now;
    // The candles came but no live price does: something on the way blocks the socket.
    if (begun && now - begun > 20_000) return postMessage({ type: "error", what: "exchange", message: "no live prices" });
    if ((slept || now - heard > 15_000) && ws.onclose) lost();
    if (++n % 80 === 0 && ws.readyState === WebSocket.OPEN) ws.send('{"method":"ping"}');
    const out = b.tick(now);
    if (out.frames.length) begun = 0;
    send("live", 0, out, { problem: out.problem, fills: out.fills });
  }, 250);
}

onmessage = async ({ data: m }) => {
  if (m.type === "replay") {
    current = m.id;
    replay(m).catch((e) => postMessage({ type: "error", what: "day", message: String(e) }));
  } else if (m.type === "live") live(m).catch((e) => postMessage({ type: "error", what: "load", message: String(e) }));
};
