// Suminagashi, ink on still water. Every trade drops ink: blue for a buy, Monero's
// orange for a sell. A drop pushes everything that already floats outward and
// changes no area, so old rings grow wide and thin. After Aubrey Jaffer's
// "mathematical marbling".

const TAU = Math.PI * 2;
const MOST_RINGS = 130;
const LONGEST_EDGE = 7; // CSS pixels; a longer one gets another point
const SHORTEST_EDGE = 1.3; // a shorter one loses one
const MOST_POINTS = 700;

const INKS = {
  light: { paper: "#fbfcfd", buy: ["#0072e5", "#4da6ff", "#083a86", "#a3d1ff"], sell: ["#f26822", "#ff9d63", "#a83a00", "#ffc9a8"], coin: ["#0b1220", "#2c3849", "#475468", "#0b1220"] },
  dark: { paper: "#0a0e14", buy: ["#0081ff", "#5db0ff", "#0b4fb3", "#a5d3ff"], sell: ["#f26822", "#ff9d63", "#b8450a", "#ffc9a8"], coin: ["#eef3fa", "#c3ccd9", "#9aa7ba", "#eef3fa"] },
};

/** The size of a trade's drop in CSS pixels, for a picture of a certain width. */
export function dropSize(usd, width) {
  return Math.min(0.12 * width, (10 + 1.5 * Math.sqrt(usd)) * Math.min(1, 0.45 + width / 1800));
}

export class Marble {
  constructor(canvas) {
    this.canvas = canvas;
    this.ctx = canvas.getContext("2d", { alpha: false });
    this.rings = []; // oldest first: {points, n, ink: [side, shade] or null for clear water}
    this.growing = [];
    this.waves = [];
    this.floats = []; // words that swim along: {x, y, turned, gone()}, drawn by over
    this.drains = [];
    this.over = null; // draws what is above the ink
    this.breath = 0;
    this.frame = 0;
    this.dark = matchMedia("(prefers-color-scheme: dark)");
    this.calm = matchMedia("(prefers-reduced-motion: reduce)");
    this.dark.addEventListener("change", () => this.draw());
    new ResizeObserver(() => this.resize()).observe(canvas);
    this.stir();
    this.resize();
  }

  resize() {
    const { width, height } = this.canvas.getBoundingClientRect();
    if (!width || (width === this.width && height === this.height)) return;
    const ratio = Math.min(window.devicePixelRatio || 1, 2);
    if (this.width) {
      const dx = (width - this.width) / 2;
      const dy = (height - this.height) / 2;
      for (const { points: p, n } of this.rings) {
        for (let i = 0; i < n * 2; i += 2) {
          p[i] += dx;
          p[i + 1] += dy;
        }
      }
      for (const f of [...this.floats, ...this.drains]) {
        f.x += dx;
        f.y += dy;
      }
    }
    this.width = width;
    this.height = height;
    this.canvas.width = Math.round(width * ratio);
    this.canvas.height = Math.round(height * ratio);
    this.ctx.setTransform(ratio, 0, 0, ratio, 0, 0);
    this.draw();
  }

  /**
   * Drops the ink of one trade.
   * @param {{x: number, y: number, size: number, side: "buy"|"sell", rings?: number, time?: number, breath?: number}} trade
   *   Place and size in CSS pixels. rings is how many lines it leaves, time how many ms
   *   it takes, breath how much the water moves afterwards. The side "coin" is a meme coin:
   *   a dark disc with a rim.
   */
  drop({ x, y, size, side, rings = 2, time = 900, breath = 1 }) {
    const first = Math.floor(Math.random() * 4);
    const layers = [];
    for (let i = 0; i < rings && side !== "coin"; i++) {
      const r = size * (1 - i / (rings + 1));
      layers.push({ ink: [side, (first + i) % 4], r }, { ink: null, r: r * 0.885 });
    }
    // Each layer pushes the one before outward, so these give a disc of 0.8 and a thin rim.
    if (side === "coin") layers.push({ ink: ["coin", 0], r: size * 0.475 }, { ink: null, r: size * 0.367 }, { ink: ["coin", first], r: size * 0.8 });
    this.growing.push({ x, y, layers, at: 0, area: 0, spent: 0, time: time / layers.length, ring: null });
    this.breath = Math.max(this.breath, breath);
    this.stir();
    if (!this.calm.matches) return this.run();
    // Without motion the same happens at once, and only its end is painted.
    while (this.growing.length) this.move(16);
    this.breath = 0;
    this.draw();
  }

  /**
   * Opens a drain for some ms. All that floats turns around it, the nearer the faster,
   * and what is nearer than reach goes down. It is the opposite of a drop: it takes area
   * away at one place. Several may be open at once.
   * @param {{x: number, y: number, reach: number, turns?: number, ms?: number}} drain
   *   turns is how often the water goes round at half of the reach.
   */
  open({ x, y, reach, turns = 1, ms = 2600 }) {
    const area = reach * reach;
    this.drains.push({ x, y, area, turn: (turns * TAU * area) / 4, ms, spent: 0 });
    if (!this.calm.matches) return this.run();
    while (this.move(16));
    this.draw();
  }

  /** Lets some ms of water go down the drains. */
  sink(ms) {
    for (const d of this.drains) {
      const until = (t) => (t >= d.ms ? 1 : (t / d.ms) ** 2 * (3 - (2 * t) / d.ms)); // opens and closes gently
      const part = until(d.spent + ms) - until(d.spent);
      d.spent += ms;
      const steps = Math.max(1, Math.ceil(part * 120)); // or a line that turns fast gets corners
      const [less, turn] = [(d.area * part) / steps, (d.turn * part) / steps];
      for (let i = 0; i < steps; i++) {
        for (const ring of this.rings) {
          const { points: p, n } = ring;
          for (let k = 0; k < n * 2; k += 2) {
            const [a, b] = around(p[k] - d.x, p[k + 1] - d.y, less, turn);
            p[k] = d.x + a;
            p[k + 1] = d.y + b;
          }
          refine(ring);
        }
        for (const f of this.floats) {
          const [a, b, w] = around(f.x - d.x, f.y - d.y, less, turn);
          f.x = d.x + a;
          f.y = d.y + b;
          f.turned += w;
        }
      }
      this.rings = this.rings.filter(({ points: p, n }) => {
        for (let k = 0; k < n * 2; k += 2) if (Math.abs(p[k] - d.x) > CORE || Math.abs(p[k + 1] - d.y) > CORE) return true;
        return false;
      });
      this.floats = this.floats.filter((f) => {
        if (Math.hypot(f.x - d.x, f.y - d.y) > CORE) return true;
        f.gone?.();
        return false;
      });
    }
    this.drains = this.drains.filter((d) => d.spent < d.ms);
  }

  /** The water is never quite still: a few slow waves bend every ring a little. */
  stir() {
    this.waves = Array.from({ length: 4 }, () => {
      const a = Math.random() * TAU;
      const k = TAU / (180 + Math.random() * 420);
      return { x: Math.cos(a) * k, y: Math.sin(a) * k, p: Math.random() * TAU, a: (0.5 + Math.random()) / k / 8 };
    });
  }

  blow(force) {
    for (const { points: p, n } of this.rings) {
      for (let i = 0; i < n * 2; i += 2) {
        let vx = 0;
        let vy = 0;
        for (const w of this.waves) {
          const c = Math.cos(p[i] * w.x + p[i + 1] * w.y + w.p) * w.a;
          vx += c * w.y;
          vy -= c * w.x;
        }
        p[i] += vx * force;
        p[i + 1] += vy * force;
      }
    }
  }

  /** Pulls a stylus through the ink, from where the pointer was to where it is. */
  comb(x, y, dx, dy) {
    const reach = 2 * 32 * 32;
    for (const { points: p, n } of this.rings) {
      for (let i = 0; i < n * 2; i += 2) {
        const a = p[i] - x;
        const b = p[i + 1] - y;
        const f = Math.exp(-(a * a + b * b) / reach);
        if (f > 0.01) {
          p[i] += dx * f;
          p[i + 1] += dy * f;
        }
      }
    }
    this.combed = true;
    this.run();
  }

  /** Lets all drops grow for some ms and says whether any still does. */
  step(ms) {
    for (const g of [...this.growing]) {
      const layer = g.layers[g.at];
      if (!g.ring) {
        g.ring = circle(g.x, g.y, layer.ink);
        this.rings.push(g.ring);
        g.area = 0.25;
        g.spent = 0;
      }
      g.spent += ms;
      const share = Math.min(1, g.spent / g.time);
      const area = 0.25 + (layer.r * layer.r - 0.25) * (1 - (1 - share) ** 3);
      // In small steps, or a line that stretches fast gets corners.
      const from = Math.sqrt(g.area);
      const steps = Math.min(12, Math.ceil((Math.sqrt(area) - from) / 4));
      for (let i = 1; i <= steps; i++) {
        const r = from + ((Math.sqrt(area) - from) * i) / steps;
        push(this.rings, this.floats, g.x, g.y, r * r - g.area);
        g.area = r * r;
        for (const ring of this.rings) refine(ring);
      }
      if (share === 1) {
        g.ring = null;
        if (++g.at === g.layers.length) this.growing.splice(this.growing.indexOf(g), 1);
      }
    }
    this.forget();
    return this.growing.length > 0;
  }

  forget() {
    const m = 60;
    this.rings = this.rings.filter(({ points: p, n }) => {
      for (let i = 0; i < n * 2; i += 2) {
        if (p[i] > -m && p[i] < this.width + m && p[i + 1] > -m && p[i + 1] < this.height + m) return true;
      }
      return false;
    });
    if (this.rings.length > MOST_RINGS) this.rings.splice(0, this.rings.length - MOST_RINGS);
  }

  /** Lets some ms pass: drops grow and the water moves. Says whether anything still does. */
  move(ms) {
    let busy = this.step(ms) || this.combed;
    if (this.drains.length) {
      this.sink(ms);
      busy = true;
    }
    this.combed = false;
    if (!busy) this.breath *= Math.exp(-ms / 800);
    const moves = this.breath > 0.02;
    if (moves) {
      this.blow((this.breath * ms) / 16);
      for (const ring of this.rings) refine(ring);
    }
    return busy || moves;
  }

  run() {
    if (this.frame) return;
    let last = performance.now();
    const tick = (now) => {
      const more = this.move(Math.min(now - last, 40));
      last = now;
      this.draw();
      this.frame = more ? requestAnimationFrame(tick) : 0;
    };
    this.frame = requestAnimationFrame(tick);
  }

  draw() {
    const { ctx } = this;
    const inks = this.dark.matches ? INKS.dark : INKS.light;
    ctx.fillStyle = inks.paper;
    ctx.fillRect(0, 0, this.width, this.height);
    for (const { points: p, n, ink } of this.rings) {
      const end = n * 2;
      ctx.beginPath();
      ctx.moveTo((p[end - 2] + p[0]) / 2, (p[end - 1] + p[1]) / 2);
      for (let i = 0; i < end; i += 2) {
        const j = (i + 2) % end;
        ctx.quadraticCurveTo(p[i], p[i + 1], (p[i] + p[j]) / 2, (p[i + 1] + p[j + 1]) / 2);
      }
      ctx.fillStyle = ink ? inks[ink[0]][ink[1]] : inks.paper;
      ctx.fill();
    }
    this.over?.(ctx);
  }
}

function circle(x, y, ink) {
  const n = 40;
  const points = new Float32Array(n * 2);
  for (let i = 0; i < n; i++) {
    points[i * 2] = x + Math.cos((i / n) * TAU) * 0.5;
    points[i * 2 + 1] = y + Math.sin((i / n) * TAU) * 0.5;
  }
  return { points, n, ink };
}

/** Everything makes room for more area (a squared radius) at a place. */
function push(rings, floats, x, y, more) {
  if (more <= 0) return;
  const f = (a, b) => Math.sqrt(1 + more / Math.max(a * a + b * b, 0.01));
  for (const { points: p, n } of rings) {
    for (let i = 0; i < n * 2; i += 2) {
      const a = p[i] - x;
      const b = p[i + 1] - y;
      const by = f(a, b);
      p[i] = x + a * by;
      p[i + 1] = y + b * by;
    }
  }
  for (const w of floats) {
    const by = f(w.x - x, w.y - y);
    w.x = x + (w.x - x) * by;
    w.y = y + (w.y - y) * by;
  }
}

const CORE = 7; // CSS pixels; under a drain nobody sees what happens

/** Where a point at a, b goes when a drain at 0, 0 takes some area, and how far it turned. */
function around(a, b, less, turn) {
  const d = a * a + b * b;
  if (d <= less) return [0, 0, 0];
  const f = Math.sqrt(1 - less / d);
  const w = turn / Math.max(d, CORE * CORE);
  const c = Math.cos(w) * f;
  const s = Math.sin(w) * f;
  return [a * c - b * s, a * s + b * c, w];
}

/** Keeps the points of a line about evenly far apart while it stretches and shrinks. */
function refine(ring) {
  const { points: p, n } = ring;
  const gap = (i, j) => Math.abs(p[i] - p[j]) + Math.abs(p[i + 1] - p[j + 1]);
  let change = 0;
  let close = false;
  for (let i = 0; i < n * 2; i += 2) {
    const d = gap(i, (i + 2) % (n * 2));
    if (d > LONGEST_EDGE) change++;
    else if (d < SHORTEST_EDGE) close = true;
  }
  if (n < 48) close = false; // a young drop needs all its points
  if (n + change > MOST_POINTS) change = 0;
  if (!change && !close) return;
  const q = new Float32Array((n + change) * 2);
  let k = 0;
  let skipped = false;
  for (let i = 0; i < n * 2; i += 2) {
    const j = (i + 2) % (n * 2);
    const d = gap(i, j);
    if (close && !skipped && d < SHORTEST_EDGE) {
      skipped = true; // never two in a row
      continue;
    }
    skipped = false;
    q[k++] = p[i];
    q[k++] = p[i + 1];
    if (change && d > LONGEST_EDGE) {
      q[k++] = (p[i] + p[j]) / 2;
      q[k++] = (p[i + 1] + p[j + 1]) / 2;
    }
  }
  ring.points = q;
  ring.n = k / 2;
}

/**
 * Fills the water with trades that are over, one right after the other. where returns
 * the place of the next drop. Resolves when all have fallen.
 */
export async function pour(marble, trades, where, { every = 70 } = {}) {
  for (const t of trades) {
    marble.drop({ ...where(), size: dropSize(t.usd, marble.width), side: t.side, rings: lines(t.usd), time: every, breath: 5 });
    if (!marble.calm.matches) await new Promise((done) => setTimeout(done, every));
  }
}

/** How many lines a trade leaves: one for small ones, four from ten thousand dollars. */
export function lines(usd) {
  return Math.min(4, Math.max(1, Math.floor(Math.log10(Math.max(usd, 1)))));
}
