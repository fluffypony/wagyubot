package strategy

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/market"
)

var grids = Grids{
	Spot: hl.Market{Coin: core.HXMR, SzDecimals: 5, Spot: true},
	Perp: hl.Market{Coin: core.XMR, SzDecimals: 3},
}

var params = Params{Budget: 1000, Cap: 0.4, Clip: 0.15, Levels: 2, Edge: 7, Step: 3, Skew: 1.5, Give: 10, Band: 0.08}

func setup(perp, premium, usual float64, spot core.Book) *market.Market {
	m := market.New()
	m.Seed(usual)
	m.Apply(0, core.BookEvent{Coin: core.XMR, Book: core.Book{Bids: []core.Level{{Px: grids.Perp.RoundPx(perp*0.9999, true), Sz: 9}}, Asks: []core.Level{{Px: grids.Perp.RoundPx(perp*1.0001, false), Sz: 9}}}})
	m.Spot, m.Fast = spot, premium
	return m
}

func randomBook(r *rand.Rand, mid float64) core.Book {
	var b core.Book
	bid, ask := mid*(1-r.Float64()*0.002), mid*(1+r.Float64()*0.002)
	for range 1 + r.IntN(20) {
		b.Bids = append(b.Bids, core.Level{Px: grids.Spot.RoundPx(bid, true), Sz: r.Float64() * 5})
		b.Asks = append(b.Asks, core.Level{Px: grids.Spot.RoundPx(ask, false), Sz: r.Float64() * 5})
		bid *= 1 - 1e-4 - r.Float64()*0.002
		ask *= 1 + 1e-4 + r.Float64()*0.002
	}
	return b
}

// Whatever the market looks like, our orders must obey these rules.
func TestWantNeverBreaksTheRules(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 20_000 {
		price := 50 + r.Float64()*1000
		premium := r.NormFloat64() * 80
		m := setup(price, premium, r.NormFloat64()*80, randomBook(r, price*(1+premium/1e4)))
		p := params
		p.Budget = 50 + r.Float64()*20_000
		p.Levels = 1 + r.IntN(4)
		p.Edge = r.Float64() * 20
		bal := core.Balance{USDC: r.Float64() * p.Budget, HXMR: r.Float64() * p.Budget / price}
		lim := Limits{NoBids: r.IntN(5) == 0, NoAsks: r.IntN(5) == 0, Shrink: r.Float64() * float64(r.IntN(2)), Wider: r.Float64() * float64(r.IntN(2))}
		q := Want(m, bal, core.BaseFees, grids, p, lim)

		bids, asks := 0.0, 0.0
		for _, o := range q.Orders {
			usd := o.Px * o.Sz
			if usd < core.MinOrderUSD || o.Tif != core.PostOnly || o.Coin != core.HXMR {
				t.Fatalf("%+v", o)
			}
			if other := m.Spot.Side(-o.Side); len(other) > 0 && o.Side.F()*(o.Px-other[0].Px) >= 0 {
				t.Fatalf("crosses the book: %+v against %+v", o, other[0])
			}
			worst := m.Price() * (1 + (q.Centre-o.Side.F()*q.Half)/1e4)
			if o.Side.F()*(o.Px-worst) > 1e-9 {
				t.Fatalf("more generous than allowed: %+v, limit %f", o, worst)
			}
			if o.Px != grids.Spot.RoundPx(o.Px, true) || o.Sz != grids.Spot.RoundSz(o.Sz) {
				t.Fatalf("off the grid: %+v", o)
			}
			if o.Side == core.Buy {
				bids += usd
			} else {
				asks += o.Sz
			}
		}
		held := bal.HXMR * math.Max(m.Worth(), m.Price())
		if limit := p.Cap * p.Budget * (1 - lim.Shrink); bids > 0 && held+bids > limit+1e-6 {
			t.Fatalf("holds %.2f and bids for %.2f, cap %.2f", held, bids, limit)
		}
		if bids > bal.USDC || asks > bal.HXMR+1e-9 {
			t.Fatalf("offers more than it has: bids %.2f of %.2f USDC, asks %.5f of %.5f HXMR", bids, bal.USDC, asks, bal.HXMR)
		}
		if lim.NoBids && bids > 0 || lim.NoAsks && asks > 0 {
			t.Fatalf("ignored a limit: %+v", lim)
		}
	}
}

// The exchange takes no order below 10 dollars. The smallest account must still trade,
// also at the calm setting and when something halves the sizes.
func TestTheSmallestAccountTrades(t *testing.T) {
	m := setup(437, 0, 0, core.Book{})
	p := params
	p.Budget, p.Cap, p.Clip = 100, 0.25, 0.10
	for _, lim := range []Limits{{}, {Shrink: 0.5}} {
		q := Want(m, core.Balance{USDC: 100}, core.BaseFees, grids, p, lim)
		if len(q.Orders) == 0 {
			t.Fatalf("no orders with %+v", lim)
		}
		for _, o := range q.Orders {
			bought := core.Balance{USDC: 100 - o.Sz*o.Px, HXMR: o.Sz}
			if h := Hedge(m, bought, grids, p, lim); h == nil || h.Sz*h.Px < core.MinOrderUSD {
				t.Fatalf("a fill of %+v cannot be hedged: %+v", o, h)
			}
		}
	}
}

// Away is what the dashboard shows for a distance. It must be where the orders of a
// balanced account stand, also in a market that hardly moves.
func TestAwayIsWhereTheOrdersStand(t *testing.T) {
	m := setup(400, 20, 20, core.Book{Bids: []core.Level{{Px: 380, Sz: 9}}, Asks: []core.Level{{Px: 420, Sz: 9}}})
	if m.Swing() >= minSwing {
		t.Fatal("this market must be a quiet one")
	}
	p := params
	p.Give = 0
	half := p.Cap * p.Budget / 2 / m.Worth()
	for _, edge := range []float64{1, 3.5, 14} {
		p.Edge = edge
		q := Want(m, core.Balance{USDC: 1000, HXMR: half}, core.BaseFees, grids, p, Limits{})
		want := m.Fair() - Away(m, core.BaseFees, edge)/1e4*m.Price()
		if len(q.Orders) == 0 || math.Abs(q.Orders[0].Px-want) > 0.02 {
			t.Fatalf("distance %g: want a bid at %.3f, got %+v", edge, want, q.Orders)
		}
	}
}

func TestPauseAndExitTakeQuotesAway(t *testing.T) {
	m := setup(350, 0, 0, randomBook(rand.New(rand.NewPCG(3, 4)), 350))
	bal := core.Balance{USDC: 800, HXMR: 0.5}
	if len(Want(m, bal, core.BaseFees, grids, params, Limits{}).Orders) != 4 {
		t.Fatal("expected two bids and two asks")
	}
	for _, l := range []Limits{{Pause: true}, {Exit: Orderly}, {Exit: Urgent}, {Exit: Flee}} {
		if q := Want(m, bal, core.BaseFees, grids, params, l); len(q.Orders) != 0 {
			t.Fatalf("%+v still quotes", l)
		}
	}
}

func TestQuotesLeanAgainstInventory(t *testing.T) {
	m := setup(350, 0, 0, randomBook(rand.New(rand.NewPCG(3, 4)), 350))
	centre := func(hxmr float64) float64 {
		return Want(m, core.Balance{USDC: 900, HXMR: hxmr}, core.BaseFees, grids, params, Limits{}).Centre
	}
	half := params.Cap * params.Budget / 2 / 350
	if c := centre(half); math.Abs(c) > 0.01 {
		t.Fatalf("at half the cap the quotes must be centred, got %.2f", c)
	}
	if centre(0) <= 0 || centre(2*half) >= 0 {
		t.Fatal("without HXMR the bot must bid higher, with a full load it must offer lower")
	}
}

// News and the agent can only set limits. A limit must never make the bot buy or sell more
// at any price than it would without one, or whoever sets it could make the bot trade.
// (Smaller orders divide what we hold in another way: that can add one of the smallest size.)
func TestNoLimitMakesUsMoreGenerous(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	// at is how much the orders of a side trade at a price or a worse one for us, give or
	// take the rounding of prices.
	at := func(orders []core.Order, side core.Side, px float64) (sz float64) {
		for _, o := range orders {
			if o.Side == side && side.F()*(o.Px/px-1) >= -1e-4 {
				sz += o.Sz
			}
		}
		return sz
	}
	for range 20_000 {
		price := 50 + r.Float64()*1000
		m := setup(price, r.NormFloat64()*80, r.NormFloat64()*80, randomBook(r, price))
		p := params
		p.Edge = 1 + r.Float64()*13
		bal := core.Balance{USDC: r.Float64() * p.Budget, HXMR: r.Float64() * p.Budget / price}
		lim := Limits{NoBids: r.IntN(3) == 0, Shrink: r.Float64(), Wider: r.Float64() * float64(r.IntN(3))}
		free := Want(m, bal, core.BaseFees, grids, p, Limits{}).Orders
		held := Want(m, bal, core.BaseFees, grids, p, lim).Orders
		for _, o := range held {
			if with, without := at(held, o.Side, o.Px), at(free, o.Side, o.Px); with > without+1.1*minClip/o.Px {
				t.Fatalf("with %+v the bot has %v on the %s side at %v, and %v without it: %+v, %+v", lim, with, o.Side, o.Px, without, held, free)
			}
		}
	}
}

func TestPlace(t *testing.T) {
	b := core.Book{
		Bids: []core.Level{{Px: 350, Sz: 1}, {Px: 349, Sz: 1}, {Px: 348.99, Sz: 1}, {Px: 340, Sz: 1}},
		Asks: []core.Level{{Px: 351, Sz: 1}, {Px: 352, Sz: 1}},
	}
	for _, c := range []struct {
		name        string
		side        core.Side
		worst, give float64
		want        float64
	}{
		{"rest one step in front of the next bid", core.Buy, 349.2, 10, 349.01},
		{"nobody near: stay within what we give", core.Buy, 345, 10, 344.65},
		{"no room to give", core.Buy, 349.2, 0, 349.2},
		{"join a bid at exactly our limit", core.Buy, 349, 10, 349},
		{"never cross", core.Buy, 360, 10, 350.63},
		{"the same for offers", core.Sell, 351.8, 10, 351.99},
		{"never cross with an offer", core.Sell, 300, 0, 350.01},
	} {
		if got := place(b, grids.Spot, c.side, c.worst, c.give); math.Abs(got-c.want) > 1e-6 {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestHedge(t *testing.T) {
	m := setup(350, 0, 0, core.Book{})
	parts := core.Balance{USDC: 900} // -0.036 + 0.012 is not -0.024 in floats
	parts.Apply(core.Fill{Coin: core.XMR, Side: core.Sell, Px: 350, Sz: 0.036})
	parts.Apply(core.Fill{Coin: core.XMR, Side: core.Buy, Px: 350, Sz: 0.012})
	for _, c := range []struct {
		name   string
		bal    core.Balance
		exit   Exit
		side   core.Side
		sz     float64
		reduce bool
	}{
		{"inside the band", core.Balance{USDC: 900, HXMR: 0.2}, Stay, 0, 0, false},
		{"sell against HXMR", core.Balance{USDC: 600, HXMR: 1}, Stay, core.Sell, 1, false},
		{"add to a short", core.Balance{USDC: 600, HXMR: 1.5, Perp: -1}, Stay, core.Sell, 0.5, false},
		{"buy back after selling HXMR", core.Balance{USDC: 900, HXMR: 0.5, Perp: -1}, Stay, core.Buy, 0.5, true},
		{"close everything at the end, band or not", core.Balance{USDC: 900, Perp: -0.1}, Orderly, core.Buy, 0.1, true},
		{"close it although a little HXMR stays", core.Balance{USDC: 900, HXMR: 0.025, Perp: -0.048}, Orderly, core.Buy, 0.048, true},
		{"close the last rest, however small", core.Balance{USDC: 900, Perp: -0.012}, Orderly, core.Buy, 0.012, true},
		{"also when it is what several trades left", parts, Orderly, core.Buy, 0.024, true},
		{"nothing is left to close", core.Balance{USDC: 900, Perp: -1e-9}, Orderly, 0, 0, false},
		{"but not while there is something to sell", core.Balance{USDC: 900, HXMR: 0.1, Perp: -0.11}, Flee, 0, 0, false},
		{"and not just because of that", core.Balance{USDC: 900, HXMR: 0.025, Perp: -0.048}, Stay, 0, 0, false},
	} {
		o := Hedge(m, c.bal, grids, params, Limits{Exit: c.exit})
		if c.side == 0 {
			if o != nil {
				t.Errorf("%s: %+v", c.name, o)
			}
			continue
		}
		if o == nil || o.Side != c.side || math.Abs(o.Sz-c.sz) > 1e-9 || o.ReduceOnly != c.reduce || o.Coin != core.XMR {
			t.Errorf("%s: %+v", c.name, o)
			continue
		}
		if o.Tif != core.Taker || o.Side.F()*(o.Px-m.Perp.Side(-o.Side)[0].Px) <= 0 {
			t.Errorf("%s: a hedge must reach through the book: %+v", c.name, o)
		}
	}
}

// Nobody can close a short while the perp has no asks. An orderly sale waits for the short
// that is there, so what has no hedge yet gets one meanwhile.
func TestHedgeOfAnExitWithoutAsks(t *testing.T) {
	m := setup(350, 0, 0, core.Book{})
	m.Perp.Asks = nil
	for _, c := range []struct {
		name string
		bal  core.Balance
		exit Exit
		want float64
	}{
		{"trading goes on", core.Balance{USDC: 600, HXMR: 1}, Stay, 1},
		{"an orderly sale opens none", core.Balance{USDC: 600, HXMR: 1}, Orderly, 0},
		{"but it completes the one that it waits for", core.Balance{USDC: 600, HXMR: 1.5, Perp: -1}, Orderly, 0.5},
		{"an urgent sale waits for nothing", core.Balance{USDC: 600, HXMR: 1.5, Perp: -1}, Urgent, 0},
		{"and neither does a flight", core.Balance{USDC: 600, HXMR: 1.5, Perp: -1}, Flee, 0},
	} {
		got := 0.0
		if o := Hedge(m, c.bal, grids, params, Limits{Exit: c.exit}); o != nil && o.Side == core.Sell {
			got = o.Sz
		}
		if math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: sells %v, want %v", c.name, got, c.want)
		}
		if waits := Sell(m, c.bal, grids, c.exit, 0) == nil; c.exit == Orderly && c.bal.Perp < 0 && !waits {
			t.Errorf("%s: the sale does not wait", c.name)
		}
	}
}

func TestSell(t *testing.T) {
	b := core.Book{Bids: []core.Level{{Px: 349, Sz: 1}}, Asks: []core.Level{{Px: 351, Sz: 1}}}
	m := setup(350, 0, 0, b)
	bal := core.Balance{HXMR: 1.234567}
	first := Sell(m, bal, grids, Orderly, 0)
	if first.Tif != core.PostOnly || first.Px <= 350 || first.Sz != 1.23456 {
		t.Fatalf("%+v", first)
	}
	later := Sell(m, bal, grids, Orderly, 120_000)
	if later.Px >= first.Px || later.Tif != core.PostOnly {
		t.Fatalf("the offer must come down: %+v", later)
	}
	if end := Sell(m, bal, grids, Orderly, 600_000); end.Tif != core.Taker || end.Px > 349 {
		t.Fatalf("after ten minutes it must take the bid: %+v", end)
	}
	now := Sell(m, bal, grids, Urgent, 0)
	if now.Tif != core.Taker || now.Px > 350*0.971 || now.Px < 350*0.969 {
		t.Fatalf("%+v", now)
	}
	flee := Sell(m, bal, grids, Flee, 3_600_000)
	if flee.Tif != core.Taker || flee.Px >= now.Px || flee.Px < 349*0.499 {
		t.Fatalf("%+v", flee)
	}
	m.Spot.Bids[0].Px = 330 // the book has emptied
	if o := Sell(m, bal, grids, Urgent, 60_000); o != nil {
		t.Fatalf("sells far below the fair price: %+v", o)
	}
	if Sell(m, bal, grids, Flee, 0) == nil {
		t.Fatal("must sell now")
	}
	if Sell(m, core.Balance{HXMR: 0.02}, grids, Flee, 0) != nil {
		t.Fatal("the exchange takes no orders below 10 dollars")
	}
}

// In a crash HXMR is worth less every minute. That must not make room to buy more.
func TestCrashMakesNoRoom(t *testing.T) {
	full := core.Balance{USDC: 600, HXMR: params.Cap * params.Budget / 350}
	m := setup(350, -2000, 0, core.Book{Bids: []core.Level{{Px: 279, Sz: 1}}, Asks: []core.Level{{Px: 281, Sz: 1}}})
	for _, o := range Want(m, full, core.BaseFees, grids, params, Limits{}).Orders {
		if o.Side == core.Buy {
			t.Fatalf("buys into the crash: %+v", o)
		}
	}
}
