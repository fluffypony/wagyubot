// Package strategy decides which orders we want to have. It keeps no state and
// reads no clock: the same market, balance and settings always give the same answer.
//
// The idea in short. HXMR trades at a premium or discount to the Monero perp.
// Takers push it away when they trade more than the book holds, and it comes back.
// We rest orders on both sides of where the premium should settle, far enough out
// that a fill still pays after every fee, and hedge what we get with the perp.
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
	Rho    float64 `json:"rho"`    // how much of the current premium should last
	Give   float64 `json:"give"`   // how much further out we may rest when nobody is in between
	Band   float64 `json:"band"`   // exposure to the Monero price we accept before hedging
	TolIn  float64 `json:"tolIn"`  // an order may be this much more generous than wanted
	TolOut float64 `json:"tolOut"` // or this much less, before we spend an action on it
	// Monero keeps the whole budget exposed to the Monero price, so that profit is
	// counted in XMR. Without it the bot holds no price risk and counts dollars.
	Monero bool `json:"monero"`
}

// Exit says how fast to sell the HXMR.
type Exit int

const (
	Stay    Exit = iota
	Orderly      // rest an offer and lower it until it sells
	Urgent       // sell now at almost any price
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
	Swing    float64 `json:"swing"`    // how much the premium moves in a minute, bps
	Forecast float64 `json:"forecast"` // where we expect the premium to settle, bps
	Centre   float64 `json:"centre"`   // the same after leaning for inventory
	Half     float64 `json:"half"`     // distance from the centre to the first order
	Target   float64 `json:"target"`   // USD of HXMR we would like to hold
	Orders   []core.Order
}

// minSwing keeps the distances sane in a market that hardly moves, in bps.
const minSwing = 1.5

// HedgeCost is what hedging one fill usually costs, as a fraction: half of the
// hedges rest, half take, and the perp spread costs about 1 bp.
func HedgeCost(f core.Fees) float64 { return (f.PerpMaker+f.PerpTaker)/2 + 0.0001 }

// Want returns the resting HXMR orders we would like to have. Slots are "b0", "b1"…
// for bids and "a0", "a1"… for asks.
func Want(m *market.Market, bal core.Balance, fees core.Fees, g Grids, p Params, lim Limits) Quotes {
	perp := m.Price()
	limit := p.Cap * p.Budget * (1 - lim.Shrink)
	clip := p.Clip * p.Budget * (1 - lim.Shrink)
	have := bal.HXMR * m.Fair()

	swing := math.Max(m.Swing(), minSwing)
	q := Quotes{Swing: swing, Forecast: m.Slow + p.Rho*(m.Fast-m.Slow), Target: limit / 2}
	lean := 0.0
	if limit > 0 {
		lean = p.Skew * swing * math.Min(2*have/limit-1, 2)
	}
	q.Centre = q.Forecast - lean
	q.Half = core.Bps(fees.SpotMaker+HedgeCost(fees)) + p.Edge*swing*(1+lim.Wider)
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
			coins, usd = math.Inf(1), math.Min(limit-have, bal.USDC*0.75)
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

// Exposure is how much Monero we hold beyond the goal, in XMR. Positive means we
// have to sell the perp.
func Exposure(m *market.Market, bal core.Balance, p Params, lim Limits) float64 {
	goal := 0.0
	if p.Monero && lim.Exit == Stay {
		goal = math.Min(p.Budget, bal.Equity(m.Fair(), m.Price())) / m.Price()
	}
	return bal.Delta() - goal
}

// Hedge returns the perp order that brings the exposure back to the goal, or nil
// when it is inside the band. now means take instead of rest.
func Hedge(m *market.Market, bal core.Balance, g Grids, p Params, lim Limits, now bool) *core.Order {
	x := Exposure(m, bal, p, lim)
	usd := math.Abs(x) * m.Price()
	if usd < core.MinOrderUSD+1 || lim.Exit == Stay && usd <= p.Band*p.Budget {
		return nil
	}
	o := &core.Order{Slot: "h", Coin: core.XMR, Side: core.Sell, Sz: g.Perp.RoundSz(math.Abs(x)), Tif: core.PostOnly}
	if x < 0 {
		o.Side = core.Buy
	}
	// Reduce-only keeps a duplicate hedge from opening a position the other way.
	o.ReduceOnly = bal.Perp*o.Side.F() < 0 && o.Sz <= math.Abs(bal.Perp)
	if now {
		o.Tif = core.Taker
		o.Px = g.Perp.RoundPx(m.Perp.Side(-o.Side)[0].Px*(1+o.Side.F()*0.003), o.Side == core.Sell)
		return o
	}
	best := m.Perp.Side(o.Side)[0].Px
	px := best + o.Side.F()*g.Perp.Tick(best) // one step in front of the others
	if other := m.Perp.Side(-o.Side)[0].Px; o.Side.F()*(px-other) >= 0 {
		px = best
	}
	o.Px = g.Perp.RoundPx(px, o.Side == core.Buy)
	return o
}

// Sell returns the order that gets rid of the HXMR. age is how long we have been
// trying, in ms.
func Sell(m *market.Market, bal core.Balance, g Grids, exit Exit, age int64) *core.Order {
	sz := g.Spot.RoundSz(bal.HXMR)
	bid := m.Spot.Bid()
	if sz*bid < core.MinOrderUSD {
		return nil
	}
	o := &core.Order{Slot: "x", Coin: core.HXMR, Side: core.Sell, Sz: sz}
	if exit == Urgent {
		// 3% under the best bid, then 3% more for every five seconds, down to half price.
		o.Tif = core.Taker
		o.Px = g.Spot.RoundPx(bid*math.Max(0.5, 0.97-0.03*float64(age/5_000)), true)
		return o
	}
	// Start 10 bps above fair and come down 10 bps a minute until somebody buys.
	px := m.Fair() * (1 + (10-10*float64(age)/60_000)/1e4)
	if px <= bid {
		o.Tif = core.Taker
		o.Px = g.Spot.RoundPx(bid*0.999, true)
		return o
	}
	o.Tif = core.PostOnly
	o.Px = g.Spot.RoundPx(math.Max(px, bid+g.Spot.Tick(bid)), false)
	return o
}
