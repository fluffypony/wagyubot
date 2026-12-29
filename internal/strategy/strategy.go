// Package strategy decides which orders we want to have. It keeps no state and
// reads no clock: the same market, balance and settings always give the same answer.
//
// The idea in short. HXMR trades at a premium or discount to the Monero perp.
// Takers push it away when they trade more than the book holds, and it comes back.
// We rest orders on both sides of where the premium usually is, far enough out that
// a fill still pays after every fee, and hedge what we get with the perp at once.
package strategy

import (
	"math"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/market"
)

// Params are the settings of one trader. Shares are of Budget. Edge, Step, Skew and
// the tolerances are in swings: a swing is how much the premium usually moves in a minute. The
// distance that pays changes with the market, and measured in swings it does not.
type Params struct {
	Budget float64 `json:"budget"` // USD
	Cap    float64 `json:"cap"`    // most that may sit in HXMR, resting bids included
	Clip   float64 `json:"clip"`   // size of one order
	Levels int     `json:"levels"` // orders per side
	Edge   float64 `json:"edge"`   // what a fill must earn beyond all costs
	Step   float64 `json:"step"`   // distance between orders
	Skew   float64 `json:"skew"`   // how far quotes lean to bring HXMR back to half the cap
	Give   float64 `json:"give"`   // how much further out we may rest when nobody is in between
	Band   float64 `json:"band"`   // exposure to the Monero price we accept before hedging
	TolIn  float64 `json:"tolIn"`  // an order may be this much more generous than wanted
	TolOut float64 `json:"tolOut"` // or this much less, before we spend an action on it
}

// Exit says how fast to sell the HXMR.
type Exit int

const (
	Stay    Exit = iota
	Orderly      // rest an offer and lower it until it sells
	Urgent       // sell now, but not more than 3% below the fair price
	Flee         // sell now at almost any price
)

// Limits can only make a trader more careful. The zero value limits nothing.
type Limits struct {
	Wider  float64 `json:"wider,omitempty"`  // edge added, as a share: 1 doubles it
	Shrink float64 `json:"shrink,omitempty"` // share by which sizes are cut, 0 to 1
	NoBids bool    `json:"noBids,omitempty"`
	NoAsks bool    `json:"noAsks,omitempty"`
	Pause  bool    `json:"pause,omitempty"` // no quotes; the hedge is still managed
	Exit   Exit    `json:"exit,omitempty"`
}

// And returns the strictest combination of two limits.
func (l Limits) And(o Limits) Limits {
	return Limits{
		Wider:  math.Max(l.Wider, o.Wider),
		Shrink: math.Max(l.Shrink, o.Shrink),
		NoBids: l.NoBids || o.NoBids,
		NoAsks: l.NoAsks || o.NoAsks,
		Pause:  l.Pause || o.Pause,
		Exit:   max(l.Exit, o.Exit),
	}
}

// Grids are the price and size steps of the two markets.
type Grids struct{ Spot, Perp hl.Market }

// Quotes are the numbers behind our orders, kept so that people can see them.
type Quotes struct {
	Swing  float64      `json:"swing"`  // how much the premium moves in a minute, bps
	Centre float64      `json:"centre"` // the usual premium after leaning for inventory, bps
	Half   float64      `json:"half"`   // distance from the centre to the first order, bps
	Limit  float64      `json:"limit"`  // most HXMR we may hold now, USD
	Free   float64      `json:"-"`      // what is left of it for bids, USD
	Orders []core.Order `json:"-"`
}

// minSwing keeps the distances sane in a market that hardly moves, in bps.
const minSwing = 1.5

// minClip is the smallest order in USD: a little more than the exchange wants, so that
// its hedge, which has coarser sizes, is large enough too.
const minClip = core.MinOrderUSD + 2

// HedgeCost is what hedging one fill costs, as a fraction: the fee and about 1 bp of
// spread.
func HedgeCost(f core.Fees) float64 { return f.PerpTaker + 0.0001 }

// Swing is the unit of our distances: how much the premium moves in a minute, in bps.
func Swing(m *market.Market) float64 { return math.Max(m.Swing(), minSwing) }

// Away is how far from the centre the nearest order stands, in bps, for a distance in
// swings: as far as it takes to earn that and the fees.
func Away(m *market.Market, fees core.Fees, edge float64) float64 {
	return core.Bps(fees.SpotMaker+HedgeCost(fees)) + edge*Swing(m)
}

// Want returns the resting HXMR orders we would like to have. Slots are "b0", "b1"…
// for bids and "a0", "a1"… for asks.
func Want(m *market.Market, bal core.Balance, fees core.Fees, g Grids, p Params, lim Limits) Quotes {
	perp := m.Price()
	full := p.Cap * p.Budget
	limit := full * (1 - lim.Shrink)
	clip := math.Max(p.Clip*p.Budget*(1-lim.Shrink), minClip)
	// HXMR that falls below Monero still counts in full, so that a crash does not make
	// room for more of it.
	have := bal.HXMR * math.Max(m.Worth(), perp)

	swing := Swing(m)
	q := Quotes{Swing: swing, Limit: limit, Free: limit - have}
	// A smaller limit stops purchases, but it must not make the HXMR cheaper: whoever can
	// make the bot careful could otherwise make it sell.
	lean := 0.0
	if full > 0 {
		lean = p.Skew * swing * math.Min(2*have/full-1, 2)
	}
	q.Centre = m.Slow - lean
	q.Half = Away(m, fees, p.Edge*(1+lim.Wider))
	if lim.Pause || lim.Exit != Stay {
		return q
	}

	for _, side := range []core.Side{core.Buy, core.Sell} {
		if side == core.Buy && lim.NoBids || side == core.Sell && lim.NoAsks {
			continue
		}
		coins, usd := bal.HXMR, math.Inf(1)
		if side == core.Buy {
			// Perps need margin and fees need room, so a quarter of the dollars stays free.
			coins, usd = math.Inf(1), math.Min(q.Free, bal.USDC*0.75)
		}
		for i := range p.Levels {
			px := perp * (1 + (q.Centre-side.F()*(q.Half+float64(i)*p.Step*swing))/1e4)
			px = place(m.Spot, g.Spot, side, px, p.Give)
			sz := g.Spot.RoundSz(math.Min(math.Min(clip, usd)/px, coins))
			if sz*px < core.MinOrderUSD {
				break
			}
			coins -= sz
			usd -= sz * px
			q.Orders = append(q.Orders, core.Order{Slot: slot(side, i), Coin: core.HXMR, Side: side, Px: px, Sz: sz, Tif: core.PostOnly})
		}
	}
	return q
}

func slot(s core.Side, i int) string {
	if s == core.Buy {
		return "b" + string(rune('0'+i))
	}
	return "a" + string(rune('0'+i))
}

// place turns the most generous price we accept into the price to rest at. Only
// the order book in between matters: when the next order of somebody else is
// further out, resting just in front of it gives the same place in line at a better
// price. It never crosses the book.
func place(b core.Book, g hl.Market, side core.Side, worst, give float64) float64 {
	if best := b.Side(-side); len(best) > 0 && side.F()*(worst-best[0].Px) >= 0 {
		worst = best[0].Px - side.F()*g.Tick(best[0].Px)
	}
	px := worst * (1 - side.F()*give/1e4)
	for _, l := range b.Side(side) {
		if side.F()*(l.Px-worst) > 0 {
			continue // in front of us in any case
		}
		if front := l.Px + side.F()*g.Tick(l.Px); side.F()*(front-px) > 0 {
			px = front
		}
		break
	}
	if side.F()*(px-worst) > 0 {
		px = worst
	}
	return g.RoundPx(px, side == core.Buy)
}

// Hedge returns the perp order that cancels our exposure to the Monero price, or nil
// when the exposure is small enough to keep. The order takes: one that rests costs as
// much on average, and far more when the price runs away.
func Hedge(m *market.Market, bal core.Balance, g Grids, p Params, lim Limits) *core.Order {
	x, least := bal.Delta(), core.MinOrderUSD+1.0
	if lim.Exit != Stay && bal.HXMR*m.Price() < core.MinOrderUSD+1 {
		// That may be too little to sell, so the last order closes the whole hedge. The
		// exchange lets an order that does so exactly be smaller than others.
		x, least = bal.Perp, 0
	}
	// With no asks in the perp's book nobody can close a short, so an exit, which sells the
	// HXMR, opens none, also while nobody buys the HXMR yet: a price at which nobody sells is
	// on its way up, and then the short is the larger risk. Only an orderly sale that waits for
	// its short in any case (see Sell) keeps the HXMR hedged while it waits.
	if lim.Exit != Stay && len(m.Perp.Asks) == 0 && !(lim.Exit == Orderly && bal.Perp < 0) {
		x = math.Min(x, math.Max(bal.Perp, 0))
	}
	usd, sz := math.Abs(x)*m.Price(), g.Perp.RoundSz(math.Abs(x))
	if sz == 0 || usd < least || lim.Exit == Stay && usd <= p.Band*p.Budget {
		return nil
	}
	o := &core.Order{Slot: "h", Coin: core.XMR, Side: core.Sell, Sz: sz, Tif: core.Taker}
	if x < 0 {
		o.Side = core.Buy
	}
	other := m.Perp.Side(-o.Side)
	if len(other) == 0 {
		return nil // nobody to trade with now
	}
	// Reduce-only keeps a duplicate hedge from opening a position the other way.
	o.ReduceOnly = bal.Perp*o.Side.F() < 0 && o.Sz <= math.Abs(bal.Perp)
	o.Px = g.Perp.RoundPx(other[0].Px*(1+o.Side.F()*0.003), o.Side == core.Sell)
	return o
}

// Sell returns the order that gets rid of the HXMR, or nil when there is nothing to
// do right now. age is how long we have been trying, in ms.
func Sell(m *market.Market, bal core.Balance, g Grids, exit Exit, age int64) *core.Order {
	sz := g.Spot.RoundSz(bal.HXMR)
	bid := m.Spot.Bid()
	if sz*bid < core.MinOrderUSD {
		return nil
	}
	// Without asks in the perp book the short cannot be closed, and a sale would leave it bare.
	// An orderly sale waits for that, but HXMR that may be worthless is the larger risk, so the others go on.
	if exit < Urgent && bal.Perp < 0 && len(m.Perp.Asks) == 0 {
		return nil
	}
	o := &core.Order{Slot: "x", Coin: core.HXMR, Side: core.Sell, Sz: sz, Tif: core.Taker}
	switch exit {
	case Flee:
		// 3% under the best bid, then 3% more for every five seconds, down to half price.
		o.Px = g.Spot.RoundPx(bid*math.Max(0.5, 0.97-0.03*float64(age/5_000)), true)
		return o
	case Urgent:
		o.Px = g.Spot.RoundPx(m.Fair()*0.97, true)
		if bid < o.Px {
			return nil // nobody pays that now
		}
		return o
	}
	// Start 10 bps above the market and come down 10 bps a minute until somebody buys.
	px := m.Worth() * (1 + (10-10*float64(age)/60_000)/1e4)
	if px <= bid {
		o.Px = g.Spot.RoundPx(bid*0.999, true)
		return o
	}
	o.Tif = core.PostOnly
	o.Px = g.Spot.RoundPx(math.Max(px, bid+g.Spot.Tick(bid)), false)
	return o
}
