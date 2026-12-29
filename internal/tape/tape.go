// Package tape plays recorded data through the engine: a list of real trades, a price of
// the perp for every second and its funding. There is no order book, so one is drawn around
// the last trades. That is enough to learn which trades would have reached an order at
// a given distance, but not who else stood there: Ahead says how much of that is assumed.
// The lab and the website's replay use it.
package tape

import (
	"math"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// Grids are the price and size steps of the two markets.
var Grids = strategy.Grids{
	Spot: hl.Market{Coin: core.HXMR, Asset: 11193, SzDecimals: 5, Spot: true},
	Perp: hl.Market{Coin: core.XMR, Asset: 224, SzDecimals: 3, MaxLev: 5},
}

const (
	delay      = 450 // ms from the exchange to us
	halfSpread = 6   // bps, of the drawn HXMR book
)

// Ahead is how many USD of other people's orders stand before each new order of ours in a
// replay. With this much, a replay of 30 November to 20 December 2026 earns in every week
// about what the median account earned that rested orders in HXMR and hedged all of it. As
// the first at its price it would earn two to three times as much.
const Ahead = 2000

// Trade is one HXMR trade. Side is that of whoever did not wait.
type Trade struct {
	Ms     int64
	Px, Sz float64
	Side   core.Side
}

// Tape is a stretch of recorded data.
type Tape struct {
	Start   int64             // Unix s of the first price
	Perp    []float64         // the last price of the perp in every second from Start
	Trades  []Trade           // oldest first
	Funding map[int64]float64 // what a long paid at a full hour, by its Unix s
}

// start is what every rung of a ladder has earned before a replay, in bps of the budget a
// day. The program's own start values come from December 2026, and a replay of the days
// before must not know them.
const start = 50

// Level gives every rung the same start.
func Level(l *engine.Ladder) {
	for i := range l.Rungs {
		l.Rungs[i].Sum = start * l.Rungs[i].Weight
	}
}

// Premium is how far HXMR traded from the perp: usually and lately, in bps, and when
// that was last learned.
type Premium struct {
	Slow, Fast float64
	At         float64 // ms
}

// Player plays a tape second by second.
type Player struct {
	Tape    *Tape
	Premium Premium
	next    int // the first trade not yet played
}

// From returns a player for a Unix time. It learns the usual premium from every trade
// before it.
func From(t *Tape, s int64) *Player {
	p := &Player{Tape: t}
	for ; p.next < len(t.Trades) && t.Trades[p.next].Ms < s*1000; p.next++ {
		p.learn(t.Trades[p.next])
	}
	return p
}

// End is the first second that the tape has no price for.
func (t *Tape) End() int64 { return t.Start + int64(len(t.Perp)) + 1 }

func (p *Player) learn(tr Trade) {
	// A second's price is its last one, so use the second before.
	k := tr.Ms/1000 - p.Tape.Start - 1
	if k < 0 || k >= int64(len(p.Tape.Perp)) {
		return
	}
	bps := core.Bps(tr.Px/p.Tape.Perp[k]-1) - tr.Side.F()*halfSpread
	at, l := float64(tr.Ms), &p.Premium
	if l.At == 0 {
		l.Slow, l.Fast = bps, bps
	} else {
		dt := at - l.At
		l.Slow += (l.Fast - l.Slow) * (1 - math.Exp2(-dt/(6*3_600_000)))
		l.Fast += (bps - l.Fast) * (1 - math.Exp2(-(dt+5000)/60_000))
	}
	l.At = at
}

func book(ms int64, mid, half float64, sizes ...float64) core.Book {
	b := core.Book{Time: ms}
	for n, usd := range sizes {
		d := half * float64(int(1)<<n) / 1e4
		b.Bids = append(b.Bids, core.Level{Px: mid * (1 - d), Sz: usd / mid})
		b.Asks = append(b.Asks, core.Level{Px: mid * (1 + d), Sz: usd / mid})
	}
	return b
}

// Second plays the Unix second s, which must be after Start and before End. It calls
// ticked when the engine has seen the second's prices and not yet its trades.
func (p *Player) Second(e *engine.Engine, s int64, ticked func(ms int64)) {
	px := p.Tape.Perp[s-p.Tape.Start-1]
	ms := s * 1000
	var events []core.Event
	if s%3600 == 0 {
		events = append(events, core.CtxEvent{Coin: core.XMR, Funding: p.Tape.Funding[s], Oracle: px})
	}
	if s%60 == 0 { // the bridge is open: a call for Monero needs to know
		events = append(events, core.BridgeEvent{CanDeposit: true, CanWithdraw: true})
	}
	// The tick comes last. A hedge that is on its way must meet the first price after
	// it arrives, not the one before, and funding is paid at the rate of its own hour.
	e.Apply(ms+delay, append(events,
		core.BookEvent{Coin: core.XMR, Book: book(ms, px, 1, 5000, 20000)},
		core.BookEvent{Coin: core.HXMR, Book: book(ms, px*(1+p.Premium.Fast/1e4), halfSpread, 300, 500, 1000, 2000, 4000)},
		core.TickEvent{},
	))
	ticked(ms)
	for ; p.next < len(p.Tape.Trades) && p.Tape.Trades[p.next].Ms < ms+1000; p.next++ {
		tr := p.Tape.Trades[p.next]
		if tr.Ms >= ms {
			e.Apply(tr.Ms+delay, []core.Event{core.TradeEvent{Coin: core.HXMR, Time: tr.Ms, Side: tr.Side, Px: tr.Px, Sz: tr.Sz, ID: int64(p.next)}})
		}
		p.learn(tr)
	}
}
