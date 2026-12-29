// The drain: a basin of ink in which a meme coin goes down, and the bot's bowl, into
// which the money comes. What comes out is what Wagyu quoted on one day.
import { Marble } from "/brand/marble.js";

const $ = (q) => document.querySelector(q);

// Dollars in USDC that Wagyu quoted for so many dollars of each coin.
const day = "29 December 2026";
const quoted = {
  PEPE: { 25: 22.58, 100: 97.22, 1000: 992.82 },
  SHIB: { 25: 22.56, 100: 97.13, 1000: 990.88 },
  BONK: { 25: 22.61, 100: 97.6, 1000: 997.07 },
  FARTCOIN: { 25: 22.65, 100: 97.75, 1000: 997.7 },
  BRETT: { 25: 22.72, 100: 97.54, 1000: 992.17 },
};
const money = (v) => "$" + v.toLocaleString("en-US", { minimumFractionDigits: v % 1 ? 2 : 0, maximumFractionDigits: 2 });

const basin = new Marble($("#drain-in"));
const bowl = new Marble($("#drain-out"));
const calm = matchMedia("(prefers-reduced-motion: reduce)");
const plates = { light: ["#dde3ea", "#aab4c1", "#0b1220"], dark: ["#2b3440", "#4d596b", "#030507"] };
const share = { 25: 0.2, 100: 0.26, 1000: 0.36 }; // a coin's radius, as a part of the basin's

basin.over = (ctx) => {
  const { width: w, height: h } = basin;
  for (const f of basin.floats) {
    const near = Math.min(1, Math.hypot(f.x - w / 2, f.y - h / 2) / f.from);
    ctx.save();
    ctx.translate(f.x, f.y);
    ctx.rotate(f.turned || 0);
    ctx.scale(near, near);
    ctx.font = `700 ${f.size}px Gabarito, sans-serif`;
    ctx.textAlign = "center";
    ctx.textBaseline = "middle";
    ctx.fillStyle = basin.dark.matches ? "#0a0e14" : "#fbfcfd";
    ctx.fillText(f.text, 0, 0);
    ctx.restore();
  }
  const [plate, edge, hole] = plates[basin.dark.matches ? "dark" : "light"];
  const r = Math.max(13, w * 0.055);
  ctx.beginPath();
  ctx.arc(w / 2, h / 2, r, 0, 7);
  ctx.fillStyle = plate;
  ctx.fill();
  ctx.lineWidth = 1.5;
  ctx.strokeStyle = edge;
  ctx.stroke();
  ctx.fillStyle = hole;
  for (let i = 0; i < 7; i++) {
    const a = (i / 6) * Math.PI * 2;
    const from = i < 6 ? r * 0.58 : 0;
    ctx.beginPath();
    ctx.arc(w / 2 + Math.cos(a) * from, h / 2 + Math.sin(a) * from, r * 0.17, 0, 7);
    ctx.fill();
  }
};

/** Drops a coin near the rim. When it is down the drain, the money comes out of the pipe. */
let turn = 0.7; // where on the rim the next coin falls, as an angle
function drop(coin, usd) {
  const { width: w, height: h } = basin;
  const size = (w / 2) * share[usd];
  const from = w / 2 - size - 16;
  turn += 2.4;
  const at = { x: w / 2 + Math.cos(turn) * from, y: h / 2 + Math.sin(turn) * from };
  basin.floats.push({ ...at, from, text: coin, size: Math.min(size * 0.55, (size * 2.15) / coin.length), turned: 0, gone: () => pay(quoted[coin][usd]) });
  basin.drop({ ...at, size, side: "coin", time: 260, breath: 0 });
  return from + size * 0.35; // not all of it goes down: a trail stays on the water
}
const open = (reach, ms) => basin.open({ x: basin.width / 2, y: basin.height / 2, reach, turns: 0.9, ms });
const wait = (ms) => (calm.matches ? null : new Promise((done) => setTimeout(done, ms)));

async function flush(coin, usd) {
  const reach = drop(coin, usd);
  await wait(260);
  open(reach, 2800);
}

/** What the bot gets: ink in its bowl, and a trade or two that it makes with it. */
async function pay(usd) {
  if (!calm.matches) await $("#plug").animate([{ transform: "translateX(-105%)" }, { transform: "translateX(320%)" }], { duration: 700, easing: "cubic-bezier(0.45, 0, 0.55, 1)" }).finished;
  const { width: w, height: h } = bowl;
  const size = (w / 2) * (0.14 + 0.26 * Math.sqrt(usd / 1000));
  const near = () => ({ x: w * (0.3 + 0.4 * Math.random()), y: h * (0.3 + 0.4 * Math.random()) });
  bowl.drop({ ...near(), size, side: "buy", rings: 2, time: 700 });
  await wait(650);
  bowl.drop({ ...near(), size: size * 0.7, side: "sell", rings: 2, time: 700 });
}

const form = $("#flush");
const chosen = () => [form.coin.value, +form.usd.value];
function tell() {
  const [coin, usd] = chosen();
  $("#flushed").textContent = `On ${day}, Wagyu offered ${money(quoted[coin][usd])} in USDC for ${money(usd)} of ${coin}.`;
}
form.addEventListener("change", tell);
form.addEventListener("submit", (e) => {
  e.preventDefault();
  flush(...chosen());
});
tell();

// The first time that somebody sees the basin, a few coins go down by themselves.
const seen = new IntersectionObserver(async (entries) => {
  if (!entries.some((e) => e.isIntersecting)) return;
  seen.disconnect();
  let reach;
  for (const coin of Object.keys(quoted).slice(1)) {
    reach = drop(coin, 100);
    await wait(320);
  }
  open(reach, 3600);
}, { threshold: 0.6 });
seen.observe($("#drain-in"));
