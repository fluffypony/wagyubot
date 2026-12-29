// Command web is the engine of WagyuBot for the page wagyubot.com/try: a replay of one
// day, and paper trading on live prices. It is built as WebAssembly; the same code runs
// natively to make the recorded day and to check the browser's numbers.
package main

import (
	"math"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/paper"
	"github.com/fluffypony/wagyubot/internal/strategy"
	"github.com/fluffypony/wagyubot/internal/tape"
)

// bot is one paper account with its ladder of seven others, as cmd/lab -adapt has it.
type bot struct {
	e        *engine.Engine
	accounts []*paper.Account

	out    []float64 // frames not yet taken
	events []event
	rules  map[string]bool
	// Since the count began.
	peak, fall float64
	fallAt     int64
	fills      int
	last       float64 // the last HXMR trade
	low, high  float64 // of HXMR since the last frame
}

// event is a trade of the account, or a safety rule that starts or ends.
type event struct {
	T    int64   `json:"t"` // Unix s
	Kind string  `json:"k"` // fill, on or off
	Coin string  `json:"coin,omitempty"`
	Side int     `json:"side,omitempty"` // 1 buys, -1 sells
	Px   float64 `json:"px,omitempty"`
	Sz   float64 `json:"sz,omitempty"`
	Key  string  `json:"key,omitempty"`
	Text string  `json:"text,omitempty"`
}

// A frame is this many numbers: the time in Unix s; the price of Monero; the last trade
// of HXMR, and the lowest and highest since the frame before, NaN where nobody traded; the prices of three buy
// orders and three sell orders, NaN where there is none; what the account is worth; the
// dollars of HXMR it holds; its largest fall so far and when that was; and flags.
const width = 16

const (
	noBids  = 1 << iota // a rule or a limit says to buy no more
	paused              // no quotes at all
	selling             // the bot sells and stops
	resting             // no distance pays, so the ladder rests
	full                // it holds as much HXMR as it may
)

// newBot starts an account. A replay has a drawn book, where there is no next order to
// stand in front of, so it runs without that, as the published results do. It must not
// know either which distance paid later.
func newBot(budget float64, level string, drawn bool) *bot {
	controls := engine.Controls{Budget: budget, Risk: level, News: "off"}
	base := controls.Params()
	if drawn {
		base.Give = 0
	}
	b := &bot{e: engine.New(), rules: map[string]bool{}}
	e := b.e
	open := func(name string, p strategy.Params) *engine.Trader {
		a := paper.New(p.Budget, core.BaseFees, 450)
		a.Load(paper.Saved{Balance: a.Bal})
		a.Drawn, a.Ahead = drawn, tape.Ahead // Ahead is for a drawn book only
		b.accounts = append(b.accounts, a)
		t := engine.NewTrader(name, byte(101+len(e.Traders)), p, a, tape.Grids)
		e.Traders = append(e.Traders, t)
		return t
	}
	e.Main = open("ladder", base)
	e.Main.Follows, e.Main.Bound = true, true
	e.Losses = controls.Losses()
	e.Ladder = engine.NewLadder(base, func(_ int, p strategy.Params) *engine.Trader { return open("rung", p) })
	if drawn {
		tape.Level(e.Ladder)
	}
	return b
}

// count starts what the page reports: from now on trades, rules and falls count.
func (b *bot) count(now int64) {
	b.peak, b.fall, b.fallAt, b.fills = b.value(), 0, now, 0
	b.rules = map[string]bool{}
	b.low, b.high = 0, 0
	b.e.OnFill = func(t *engine.Trader, f core.Fill) {
		if t != b.e.Main {
			return
		}
		b.fills++
		b.events = append(b.events, event{T: f.Time / 1000, Kind: "fill", Coin: f.Coin, Side: int(f.Side), Px: f.Px, Sz: f.Sz})
	}
}

func (b *bot) value() float64 {
	if b.e.Market.Price() == 0 {
		return b.e.Main.Params.Budget
	}
	return b.e.Main.Equity(b.e.Market)
}

// watch looks at the account and the rules, at a time in Unix s.
func (b *bot) watch(now int64) {
	if b.e.Market.Price() == 0 {
		return
	}
	v := b.value()
	if b.peak = max(b.peak, v); b.peak-v > b.fall {
		b.fall, b.fallAt = b.peak-v, now
	}
	active := map[string]bool{}
	for _, a := range append(b.e.Guard.Alarms(), b.e.Purse.Alarms()...) {
		if active[a.Key] = true; !b.rules[a.Key] {
			b.events = append(b.events, event{T: now, Kind: "on", Key: a.Key, Text: a.Text})
		}
	}
	for k := range b.rules {
		if !active[k] {
			b.events = append(b.events, event{T: now, Kind: "off", Key: k})
		}
	}
	b.rules = active
}

func (b *bot) traded(px float64) {
	b.last = px
	if b.low == 0 || px < b.low {
		b.low = px
	}
	b.high = max(b.high, px)
}

// frame appends one picture of the account.
func (b *bot) frame(now int64) {
	e, t := b.e, b.e.Main
	nan := math.NaN()
	orders := [6]float64{nan, nan, nan, nan, nan, nan}
	for _, o := range t.Venue.Open() {
		if o.Coin != core.HXMR || len(o.Slot) != 2 || o.Slot[1] > '2' {
			continue
		}
		switch i := int(o.Slot[1] - '0'); o.Slot[0] {
		case 'b':
			orders[i] = o.Px
		case 'a':
			orders[3+i] = o.Px
		}
	}
	held := t.Venue.Balance().HXMR * e.Market.Worth()
	flags := 0
	l := t.Limits
	if l.NoBids {
		flags |= noBids
	}
	if l.Pause {
		flags |= paused
	}
	if l.Exit != strategy.Stay {
		flags |= selling
	}
	if e.Ladder.Rest {
		flags |= resting
	}
	if t.Quotes.Limit > 0 && held > t.Quotes.Limit-core.MinOrderUSD {
		flags |= full
	}
	low, high := b.low, b.high
	if low == 0 {
		low, high = nan, nan
	}
	b.out = append(b.out, float64(now), e.Market.Price(), b.last, low, high)
	b.out = append(b.out, orders[:]...)
	b.out = append(b.out, b.value(), held, b.fall, float64(b.fallAt), float64(flags))
	b.low, b.high = 0, 0
}

// take hands over the frames and events since the last call.
func (b *bot) take() (frames []float64, events []event) {
	frames, events = b.out, b.events
	b.out, b.events = nil, nil
	return frames, events
}

// frameEvery is the time between two frames of the replay, s.
const frameEvery = 15

// replay plays a recorded day through a bot.
type replay struct {
	d     *day
	b     *bot
	p     *tape.Player
	s     int64 // the next second
	next  int   // the next trade to look at
	start float64
}

func newReplay(d *day, budget float64, level string) *replay {
	r := &replay{d: d, b: newBot(budget, level, true), p: &tape.Player{Tape: &d.Tape, Premium: d.Premium}, s: d.From}
	r.b.e.Market.Seed(d.Premium.Slow)
	return r
}

// step plays up to n seconds and reports whether any are left.
func (r *replay) step(n int) bool {
	b := r.b
	for ; n > 0 && r.s < r.d.To; n, r.s = n-1, r.s+1 {
		counted := r.s >= r.d.Mark
		if r.s == r.d.Mark {
			r.start = b.value()
			b.count(r.s)
		}
		r.p.Second(b.e, r.s, func(int64) {
			if counted {
				b.watch(r.s)
			}
		})
		for t := r.d.Tape.Trades; r.next < len(t) && t[r.next].Ms < (r.s+1)*1000; r.next++ {
			b.traded(t[r.next].Px)
		}
		if counted && (r.s+1-r.d.Mark)%frameEvery == 0 {
			b.frame(r.s + 1)
		}
	}
	return r.s < r.d.To
}

// summary is how the day went, as far as it was played.
type summary struct {
	Start  float64 `json:"start"` // what the account was worth when the count began
	Value  float64 `json:"value"`
	Profit float64 `json:"profit"`
	Fall   float64 `json:"fall"`
	FallAt int64   `json:"fallAt"`
	Fills  int     `json:"fills"`
}

func (r *replay) summary() summary {
	v := r.b.value()
	return summary{Start: r.start, Value: v, Profit: v - r.start, Fall: r.b.fall, FallAt: r.b.fallAt, Fills: r.b.fills}
}
