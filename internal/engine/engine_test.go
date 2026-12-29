package engine

import (
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/paper"
	"github.com/fluffypony/wagyubot/internal/risk"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

var grids = strategy.Grids{
	Spot: hl.Market{Coin: core.HXMR, SzDecimals: 5, Spot: true},
	Perp: hl.Market{Coin: core.XMR, SzDecimals: 3},
}

func account(name string, id byte, p strategy.Params) *Trader {
	return NewTrader(name, id, p, paper.New(p.Budget, core.BaseFees, 400), grids)
}

// world drives an engine with a random but repeatable market: a wandering price, a
// premium that swings and returns, and takers that sweep the book.
type world struct {
	r          *rand.Rand
	e          *Engine
	now        int64
	perp, prem float64
	id         int64
}

func newWorld(seed uint64, traders ...*Trader) *world {
	w := &world{r: rand.New(rand.NewPCG(seed, 7)), e: New(), now: 1_800_000_000_000, perp: 350}
	w.e.Market.Seed(0)
	w.e.Traders = traders
	return w
}

func (w *world) book(mid, half float64) core.Book {
	b := core.Book{Time: w.now - 200}
	for i := range 6 {
		d := half * math.Pow(1.7, float64(i)) / 1e4
		b.Bids = append(b.Bids, core.Level{Px: grids.Spot.RoundPx(mid*(1-d), true), Sz: 1 + w.r.Float64()*3})
		b.Asks = append(b.Asks, core.Level{Px: grids.Spot.RoundPx(mid*(1+d), false), Sz: 1 + w.r.Float64()*3})
	}
	return b
}

func (w *world) second(step func()) {
	w.now += 1000
	w.perp *= 1 + w.r.NormFloat64()*1e-4
	w.prem = w.prem*0.995 + w.r.NormFloat64()*2
	mid := w.perp * (1 + w.prem/1e4)
	w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: core.XMR, Book: w.book(w.perp, 1)}})
	w.e.Apply(w.now+100, []core.Event{core.BookEvent{Coin: core.HXMR, Book: w.book(mid, 6)}})
	if w.now/1000%600 == 0 {
		w.e.Apply(w.now+150, []core.Event{core.CtxEvent{Coin: core.XMR, Funding: 1.25e-5, Oracle: w.perp}})
	}
	if w.r.IntN(20) == 0 { // a taker sweeps some distance into the book
		side := core.Side(1 - 2*w.r.IntN(2))
		w.id++
		px := grids.Spot.RoundPx(mid*(1+side.F()*w.r.ExpFloat64()*30/1e4), side == core.Buy)
		w.e.Apply(w.now+200, []core.Event{core.TradeEvent{Coin: core.HXMR, Time: w.now, Side: side, Px: px, Sz: w.r.ExpFloat64(), ID: w.id}})
	}
	w.e.Apply(w.now+300, []core.Event{core.TickEvent{}})
	if step != nil {
		step()
	}
}

func (w *world) run(seconds int, step func()) {
	for range seconds {
		w.second(step)
	}
}

func TestAClockThatIsSetBackStopsNothing(t *testing.T) {
	a := account("a", 1, Steady)
	w := newWorld(1, a)
	w.run(1200, nil)
	w.e.last += 600_000 // it made the last decision while the clock was wrong
	n, last := 0, w.e.last
	w.run(60, func() {
		if w.e.last != last {
			n, last = n+1, w.e.last
		}
	})
	if n < 59 || len(a.Venue.Open()) == 0 {
		t.Fatalf("decided in %d of 60 seconds, %d orders", n, len(a.Venue.Open()))
	}
}

func TestLedgerExplainsEveryCent(t *testing.T) {
	p := Steady
	p.Edge = 3
	tr := account("main", 1, p)
	w := newWorld(1, tr)
	w.run(6*3600, func() {
		if d := tr.Equity(w.e.Market) - p.Budget - tr.Ledger.Total(); w.e.Market.Problem() == "" && math.Abs(d) > 1e-6 {
			t.Fatalf("the parts miss the profit by %g", d)
		}
	})
	if tr.Ledger.Fills < 20 || tr.Ledger.Hedges < 5 || tr.Ledger.Funding == 0 {
		t.Fatalf("too little happened to prove anything: %+v", tr.Ledger)
	}
}

func TestSameInputSameResult(t *testing.T) {
	run := func() (float64, Ledger) {
		tr := account("main", 1, Steady)
		w := newWorld(2, tr)
		w.run(3*3600, nil)
		return tr.Equity(w.e.Market), tr.Ledger
	}
	e1, l1 := run()
	e2, l2 := run()
	if e1 != e2 || l1 != l2 {
		t.Fatalf("two runs differ: %v %v", e1, e2)
	}
}

func TestExposureStaysSmall(t *testing.T) {
	p := Steady
	p.Edge = 3
	tr := account("main", 1, p)
	w := newWorld(3, tr)
	over, side := 0, false // seconds outside the band, and on which side
	w.run(6*3600, func() {
		bal := tr.Venue.Balance()
		if held := bal.HXMR * w.e.Market.Worth(); held > p.Cap*p.Budget*1.1 {
			t.Fatalf("holds %.0f USD of HXMR, the cap is %.0f", held, p.Cap*p.Budget)
		}
		if math.Abs(bal.Delta())*w.perp > p.Band*p.Budget*1.2 && side == (bal.Delta() > 0) {
			over++
		} else {
			over, side = 0, bal.Delta() > 0
		}
		if over > 4 { // the way there and back, in steps of a second
			t.Fatalf("exposed to the Monero price for %d s: %+v", over, bal)
		}
	})
}

func TestQuotesGoWhenDataIsStale(t *testing.T) {
	tr := account("main", 1, Steady)
	w := newWorld(4, tr)
	w.run(1200, nil)
	if len(tr.Venue.Open()) == 0 {
		t.Fatal("no quotes in a healthy market")
	}
	for range 10 { // only the clock goes on
		w.now += 1000
		w.e.Apply(w.now, []core.Event{core.TickEvent{}})
	}
	if open := tr.Venue.Open(); len(open) != 0 {
		t.Fatalf("still quoting blind: %+v", open)
	}
}

func TestHoldsApplyToSupervisedTradersAndEnd(t *testing.T) {
	main, alone := account("main", 1, Steady), account("alone", 2, Steady)
	main.Supervised = true
	w := newWorld(5, main, alone)
	w.run(1200, nil)
	w.e.Holds = []Hold{{From: Agent, Limits: strategy.Limits{Pause: true}, Until: w.now + 60_000}}
	w.run(10, nil)
	quotes := func(t *Trader) (n int) {
		for _, o := range t.Venue.Open() {
			if o.Coin == core.HXMR {
				n++
			}
		}
		return
	}
	if quotes(main) != 0 || quotes(alone) == 0 {
		t.Fatalf("main has %d quotes, the trader without agent %d", quotes(main), quotes(alone))
	}
	w.run(70, nil)
	if quotes(main) == 0 || len(w.e.Holds) != 0 {
		t.Fatal("the hold did not end")
	}
}

// told is an account that does nothing and remembers what it was told to do.
type told struct {
	Venue
	acts []core.Action
}

func (v *told) Submit(_ int64, acts []core.Action) { v.acts = append(v.acts, acts...) }

// after is what is open once the exchange has done as it was told, by slot.
func (v *told) after() map[string]core.Order {
	out := map[string]core.Order{}
	for _, o := range v.Open() {
		out[o.Slot] = o
	}
	for _, a := range v.acts {
		switch {
		case a.Place != nil:
			out[a.Place.Slot] = *a.Place
		case a.Modify != nil:
			out[a.Modify.Slot] = *a.Modify
		default:
			maps.DeleteFunc(out, func(_ string, o core.Order) bool { return o.Cloid == a.Cancel })
		}
	}
	return out
}

// Whoever sets a limit must not be able to make the bot offer a better price, also not by
// the change of an order that rests.
func TestNoLimitBringsAnOrderNearer(t *testing.T) {
	tr := account("a", 1, Steady)
	w := newWorld(9, tr)
	r := rand.New(rand.NewPCG(3, 4))
	compared, smaller := 0, 0
	w.run(4*3600, func() {
		decide := func(lim strategy.Limits) map[string]core.Order {
			c, v := *tr, &told{Venue: tr.Venue}
			c.Venue = v
			c.Decide(w.now+400, w.e.Market, lim)
			return v.after()
		}
		lim := strategy.Limits{Shrink: r.Float64() * 0.9, Wider: float64(r.IntN(2)) / 2, NoBids: r.IntN(4) == 0}
		free, held := decide(strategy.Limits{}), decide(lim)
		for slot, h := range held {
			f, ok := free[slot]
			if !ok || h.Tif != core.PostOnly {
				continue
			}
			compared++
			if h.Sz < f.Sz {
				smaller++
			}
			if h.Side.F()*(h.Px-f.Px) > 1e-9 {
				t.Fatalf("with %+v order %s has the price %v, and %v without it", lim, slot, h.Px, f.Px)
			}
		}
	})
	if compared < 10_000 || smaller < 1000 {
		t.Fatalf("too little happened to prove anything: %d, %d", compared, smaller)
	}
}

func TestExitSellsEverything(t *testing.T) {
	for _, exit := range []strategy.Exit{strategy.Orderly, strategy.Urgent, strategy.Flee} {
		p := Steady
		p.Edge = 3
		tr := account("main", 1, p)
		tr.Bound = true
		w := newWorld(6, tr)
		for i := 0; tr.Venue.Balance().HXMR*350 < 100 && i < 100; i++ {
			w.run(600, nil)
		}
		if tr.Venue.Balance().HXMR == 0 {
			t.Fatal("never bought anything")
		}
		w.e.Holds = []Hold{{From: You, Limits: strategy.Limits{Exit: exit}}}
		limit := map[strategy.Exit]int{strategy.Orderly: 1500, strategy.Urgent: 30, strategy.Flee: 30}[exit]
		w.run(limit, nil)
		if b := tr.Venue.Balance(); b.HXMR*350 > 10 || math.Abs(b.Perp) > 1e-9 {
			t.Fatalf("exit %d left %+v", exit, b)
		}
	}
}

// The exchange refuses an order below 10 dollars unless it closes the position exactly,
// and a refused order costs an action too.
func TestTheLastRestGoesAtOnce(t *testing.T) {
	for _, budget := range []float64{Steady.Budget, 800, 3_333} {
		tr := account("main", 1, Steady)
		tr.Bound = true
		w := newWorld(6, tr)
		w.run(60, nil)
		tr.Venue.(*paper.Account).Bal = core.Balance{USDC: Steady.Budget, Perp: -0.024, PerpEntry: 350}
		tr.Resize(w.e.Market, budget)
		if e := tr.Equity(w.e.Market); math.Abs(e-budget) > 1 {
			t.Errorf("with a budget of %.0f dollars the account has %.2f", budget, e)
		}
		w.e.Holds = []Hold{{From: You, Limits: strategy.Limits{Exit: strategy.Orderly}}}
		quota := tr.Venue.Quota()
		w.run(600, nil)
		if b, used := tr.Venue.Balance(), quota-tr.Venue.Quota(); b.Perp != 0 || used > 10 {
			t.Errorf("with %.0f dollars %+v is left after %d actions", budget, b, used)
		}
	}
}

// An account that used up its actions must slow down, not stop and not break the quota.
func TestLowQuota(t *testing.T) {
	p := Steady
	p.TolIn, p.TolOut = 0.01, 0.01 // wants to send a change on every move
	tr := account("main", 1, p)
	w := newWorld(7, tr)
	fills := 0
	w.run(12*3600, func() {
		if q := tr.Venue.Quota(); q < 0 && q < -int64(w.now-1_800_000_000_000)/slowly {
			t.Fatalf("quota %d", q)
		}
		fills = tr.Ledger.Fills
	})
	if tr.tol <= 1 {
		t.Fatal("the governor did nothing")
	}
	if fills == 0 {
		t.Fatal("no fills")
	}
}

func TestRation(t *testing.T) {
	tr := account("main", 1, Steady)
	tr.Quotes.Swing = 5
	quote := func(slot string, generous float64) change {
		return change{core.Action{Modify: &core.Order{Cloid: slot, Slot: slot}}, generous}
	}
	hedge := change{core.Action{Place: &core.Order{Slot: "h"}}, rankHedge + rankPlace}
	all := func() []change {
		return []change{quote("near", 6), quote("far", -20), {core.Action{Cancel: "old"}, rankCancel}, quote("bad", 40), hedge, quote("worse", 50)}
	}
	names := func(out []change) (s string) {
		for _, c := range out {
			switch {
			case c.Cancel != "":
				s += "-" + c.Cancel + " "
			case c.Modify != nil:
				s += c.Modify.Slot + " "
			default:
				s += c.Place.Slot + " "
			}
		}
		return s
	}
	// The hedge and the cancel always go. One quote may move, the most generous one.
	// The next one is dangerous where it is and comes down. The others wait.
	if got := names(tr.ration(100_000, 300, all())); got != "h -old worse -bad " {
		t.Fatal(got)
	}
	if got := names(tr.ration(101_000, 300, all())); got != "h -old -worse -bad " {
		t.Fatal(got)
	}
	// Without any quota the hedge waits for its turn as well, but it is first.
	if got := names(tr.ration(102_000, 0, all())); got != "-old -worse -bad " {
		t.Fatal(got)
	}
	if got := names(tr.ration(110_000, 0, all())); got != "h -old -worse -bad " {
		t.Fatal(got)
	}
}

// Two offers may never need more HXMR than there is, also while one of them still has
// its old size. The exchange would refuse the second one every second.
func TestOffersFitTheBalance(t *testing.T) {
	tr := account("main", 1, Steady)
	bal := core.Balance{USDC: 100, HXMR: 0.4998}
	open := []core.Order{{Slot: "a1", Coin: core.HXMR, Side: core.Sell, Px: 356.4, Sz: 0.07879}, {Slot: "b0", Coin: core.HXMR, Side: core.Buy, Px: 350, Sz: 0.2}}
	w := core.Order{Slot: "a0", Coin: core.HXMR, Side: core.Sell, Px: 355.9, Sz: 0.4215}
	if !tr.fit(&w, open, bal) || w.Sz != 0.42101 {
		t.Fatalf("offers %v of %v", w.Sz, bal.HXMR-0.07879)
	}
	w = core.Order{Slot: "a1", Coin: core.HXMR, Side: core.Sell, Px: 356.4, Sz: 0.0783}
	if !tr.fit(&w, open, bal) || w.Sz != 0.0783 {
		t.Fatal("its own old size must not count")
	}
	bid := func(limit float64) float64 {
		tr.Quotes.Free = limit
		w := core.Order{Slot: "b1", Coin: core.HXMR, Side: core.Buy, Px: 300, Sz: 0.3}
		if !tr.fit(&w, open, bal) {
			return 0
		}
		return w.Sz
	}
	if sz := bid(400); sz != 0.1 {
		t.Fatalf("bids %v with 30 dollars", sz)
	}
	if sz := bid(85); sz != 0.05 {
		t.Fatalf("bids %v with 15 dollars below the limit", sz)
	}
	open[1].Busy, open[1].Next = true, 0.25 // the other bid is about to grow
	if sz := bid(400); sz != 0.04166 {
		t.Fatalf("bids %v with 12.50 dollars", sz)
	}
	if sz := bid(85); sz != 0 {
		t.Fatalf("bids %v above the limit", sz)
	}
	bal.USDC = 200
	open = append(open, core.Order{Slot: "b1", Coin: core.HXMR, Side: core.Buy, Px: 300, Sz: 0.2})
	if sz := bid(85); sz != 0.2 {
		t.Fatalf("a bid that rests above the limit may keep its size, and gets %v", sz)
	}
	open[0].Sz = 0.49
	w = core.Order{Slot: "a0", Coin: core.HXMR, Side: core.Sell, Px: 355.9, Sz: 0.4215}
	if tr.fit(&w, open, bal) {
		t.Fatal("too little is left for an order")
	}
}

// A crash fills bids faster than the bot can take the others down, and while it changes
// their sizes. Together they must not buy more than the limit allows.
func TestACrashStopsAtTheLimit(t *testing.T) {
	worst := 0.0
	for seed := range uint64(40) {
		tr := account("main", 1, Controls{Budget: 600, Risk: "bold"}.Params())
		w := newWorld(seed, tr)
		w.run(1200, nil)
		for range 60 {
			w.now += 1000
			for i := range int64(5) {
				now := w.now + 200*i
				w.e.Apply(now, []core.Event{core.BookEvent{Coin: core.XMR, Book: w.book(w.perp, 1)}, core.TickEvent{}})
				for _, o := range tr.Venue.Open() { // somebody sells into the best bid
					if o.Slot == "b0" || o.Slot == "b1" {
						w.id++
						w.e.Apply(now+50, []core.Event{core.TradeEvent{Coin: core.HXMR, Time: now + 40, Side: core.Sell, Px: o.Px * (1 - 1e-4), Sz: 0.4 * w.r.Float64(), ID: w.id}})
						break
					}
				}
			}
			worst = math.Max(worst, tr.Venue.Balance().HXMR*math.Max(w.e.Market.Worth(), w.e.Market.Price())/tr.Quotes.Limit)
		}
	}
	// A little more is possible: a bid that is filled in part while its change is on its way
	// then rests with the whole new size.
	if worst > 1.2 {
		t.Fatalf("the bids bought %.2f times the limit", worst)
	}
}

// The limit of the bids falls and rises again, as when the bot becomes careful, while Monero
// moves. The bids follow it: they never pass it, and they never stay behind.
func TestBidsFollowTheLimit(t *testing.T) {
	for seed := range uint64(120) {
		c := Controls{Budget: []float64{100, 1000, 25_000}[seed%3], Risk: []string{"calm", "steady", "bold"}[seed/3%3]}
		tr := account("main", 1, c.Params())
		w := newWorld(seed, tr)
		w.run(1200, nil)
		bids := func() (usd float64) {
			for _, o := range tr.Venue.Open() {
				if o.Side == core.Buy && o.Coin == core.HXMR {
					usd += math.Max(o.Sz, o.Next) * o.Px
				}
			}
			return usd
		}
		for round := range 40 {
			lim := strategy.Limits{Shrink: []float64{0, 0.5, 0.2, 0.75}[w.r.IntN(4)]}
			if lim.Shrink > 0 {
				lim.Wider = 0.5
			}
			drift := w.r.NormFloat64() * 5e-4
			for i := range 20 {
				w.now += 1000
				w.perp *= 1 + drift
				mid := w.perp * (1 + w.prem/1e4)
				w.e.Market.Apply(w.now, core.BookEvent{Coin: core.XMR, Book: w.book(w.perp, 1)})
				w.e.Market.Apply(w.now, core.BookEvent{Coin: core.HXMR, Book: w.book(mid, 6)})
				tr.Handle(w.now, w.e.Market, core.TickEvent{})
				if i < 12 && w.r.IntN(10) == 0 { // somebody sells into the best bid
					for _, o := range tr.Venue.Open() {
						if o.Slot == "b0" {
							w.id++
							tr.Handle(w.now, w.e.Market, core.TradeEvent{Coin: core.HXMR, Time: w.now - 200, Side: core.Sell, Px: o.Px * (1 - 1e-4), Sz: 2 * o.Sz * w.r.Float64(), ID: w.id})
							break
						}
					}
				}
				before := bids()
				tr.Decide(w.now, w.e.Market, lim)
				if after := bids(); after > 1.01*math.Max(before, tr.Quotes.Free) {
					t.Fatalf("%+v, seed %d, round %d: %.2f dollars of bids where %.2f may be, and there were %.2f", c, seed, round, after, tr.Quotes.Free, before)
				}
			}
			for _, o := range tr.Venue.Open() {
				if o.Side != core.Buy || o.Coin != core.HXMR || o.Busy || o.Refused {
					continue
				}
				want := find(tr.Quotes.Orders, o.Slot)
				if want == nil {
					t.Fatalf("%+v, seed %d, round %d: a bid rests that nobody wants: %+v", c, seed, round, o)
				}
				if away, _ := tr.off(&o, &core.Order{Slot: o.Slot, Side: o.Side, Px: want.Px, Sz: want.Sz}); away {
					t.Fatalf("%+v, seed %d, round %d: %.5f at %.2f rests, and the bot wants %.5f at %.2f", c, seed, round, o.Sz, o.Px, want.Sz, want.Px)
				}
			}
			if want := find(tr.Quotes.Orders, "b0"); want != nil && find(tr.Venue.Open(), "b0") == nil {
				t.Fatalf("%+v, seed %d, round %d: no bid rests, and the bot wants %+v", c, seed, round, *want)
			}
		}
	}
}

func TestLadder(t *testing.T) {
	w := newWorld(8)
	w.run(1200, nil)
	l := NewLadder(Steady, func(i int, p strategy.Params) *Trader { return account("rung", byte(10+i), p) })
	if l.Edge() != Steady.Edge {
		t.Fatalf("starts at %v", l.Edge())
	}
	earn := func(hours int, bps func(rung int) float64) {
		for range hours {
			w.now += 3_600_000
			for i, tr := range l.Traders {
				tr.Ledger.Capture += bps(i) / 1e4 * Steady.Budget
			}
			before := l.At
			l.Step(w.now, w.e.Market)
			if d := l.At - before; d > 1 || d < -1 {
				t.Fatalf("jumped from rung %d to %d", before, l.At)
			}
		}
	}
	earn(1, func(int) float64 { return 0 })
	earn(24*4, func(i int) float64 { // only the widest rung pays
		if i == len(l.Rungs)-1 {
			return 5
		}
		return -5
	})
	if l.At != len(l.Rungs)-1 || l.Rest {
		t.Fatalf("at rung %d, rest %v: %+v", l.At, l.Rest, l.Rungs)
	}
	earn(24*4, func(int) float64 { return -8 })
	if !l.Rest {
		t.Fatalf("keeps trading although nothing pays: %+v", l.Rungs)
	}
	earn(24*6, func(i int) float64 { return 6 })
	if l.Rest {
		t.Fatalf("never comes back: %+v", l.Rungs)
	}
}

// testLadder is a ladder whose rungs earn what a test says.
type testLadder struct {
	*Ladder
	w *world
}

func newTestLadder() testLadder {
	w := newWorld(8)
	w.run(1200, nil)
	l := testLadder{NewLadder(Steady, func(i int, p strategy.Params) *Trader { return account("rung", byte(10+i), p) }), w}
	l.w.now += 3_600_000
	l.Step(l.w.now, l.w.e.Market)
	return l
}

// until lets rung i earn bps(i) of the budget a day, and says after how many days ok
// first held, or -1 when it did not within limit days.
func (l testLadder) until(limit float64, bps func(rung int) float64, ok func() bool) float64 {
	for h := range int(limit * 24) {
		l.w.now += 3_600_000
		for i, tr := range l.Traders {
			tr.Ledger.Capture += bps(i) / 24 / 1e4 * Steady.Budget
		}
		if l.Step(l.w.now, l.w.e.Market); ok() {
			return float64(h+1) / 24
		}
	}
	return -1
}

func every(bps float64) func(int) float64 { return func(int) float64 { return bps } }

func only(rung int, bps, others float64) func(int) float64 {
	return func(i int) float64 {
		if i == rung {
			return bps
		}
		return others
	}
}

// Every loss at all distances stops the bot in the end, a small one too. Up to 0.10.0 the
// history from before release counted for ever, and the bot traded on while every rung
// lost up to 48 bps of the budget a day.
func TestLadderRestsWhenNothingPays(t *testing.T) {
	for _, c := range []struct{ loss, days float64 }{{5, 14}, {10, 10}, {20, 7}, {50, 4}} {
		l := newTestLadder()
		if d := l.until(c.days, every(-c.loss), func() bool { return l.Rest }); d < 0 {
			t.Errorf("%v bps a day are lost everywhere, and after %v days it still trades: %+v", c.loss, c.days, l.Rungs)
		}
	}
	// A good month must not hide for long that it is over.
	l := newTestLadder()
	l.until(30, every(150), func() bool { return false })
	if d := l.until(14, every(-30), func() bool { return l.Rest }); d < 0 {
		t.Errorf("two weeks after a good month it still trades at a loss: %+v", l.Rungs)
	}
}

// A bot that rests looks at every distance, and is back days after one of them pays.
func TestLadderStartsAgain(t *testing.T) {
	for _, c := range []struct {
		before float64
		rung   int
		bps    float64
		days   float64
	}{{-20, 1, 15, 9}, {-50, 2, 30, 9}, {-50, 6, 100, 4}} {
		l := newTestLadder()
		if d := l.until(30, every(c.before), func() bool { return l.Rest }); d < 0 {
			t.Fatalf("does not rest: %+v", l.Rungs)
		}
		l.until(30, every(c.before), func() bool { return false })
		if d := l.until(c.days, only(c.rung, c.bps, c.before), func() bool { return !l.Rest }); d < 0 {
			t.Errorf("rung %d pays %v bps a day since %v days, and it still rests: %+v", c.rung, c.bps, c.days, l.Rungs)
		}
		if d := l.until(2, only(c.rung, c.bps, c.before), func() bool { return l.At == c.rung }); d < 0 {
			t.Errorf("trades at rung %d, but rung %d pays: %+v", l.At, c.rung, l.Rungs)
		}
	}
	// What is no clear profit does not start it.
	l := newTestLadder()
	l.until(30, every(-20), func() bool { return false })
	if d := l.until(30, every(3), func() bool { return !l.Rest }); d >= 0 {
		t.Errorf("starts again on 3 bps a day: %+v", l.Rungs)
	}
}

// A distance that paid once, or before release, must not keep the bot when it loses and
// another one pays.
func TestLadderLeavesADistanceThatLoses(t *testing.T) {
	l := newTestLadder()
	if d := l.until(10, only(0, 15, -20), func() bool { return l.At == 0 }); d < 0 {
		t.Errorf("at rung %d, but only rung 0 pays: %+v", l.At, l.Rungs)
	}
	l = newTestLadder()
	if l.until(30, only(6, 300, -30), func() bool { return false }); l.At != 6 {
		t.Fatalf("at rung %d, but rung 6 pays 300 bps a day", l.At)
	}
	if d := l.until(21, only(0, 15, -30), func() bool { return l.At == 0 && !l.Rest }); d < 0 {
		t.Errorf("at rung %d, rest %v, three weeks after rung 0 took over: %+v", l.At, l.Rest, l.Rungs)
	}
}

// What 0.10.0 saved goes on with the number that it showed: (prior*3 + sum) / (3 + weight).
func TestLadderRecallsAnOlderRecord(t *testing.T) {
	var old Ladder
	for i, r := range Rungs {
		old.Rungs = append(old.Rungs, Rung{Edge: r.Edge, Prior: r.Prior, Sum: float64(100 * i), Weight: 2})
	}
	old.At, old.Rest, old.Hour = 5, true, 42
	l := newTestLadder()
	l.Recall(old)
	for i, r := range l.Rungs {
		if want := (Rungs[i].Prior*3 + float64(100*i)) / 5; math.Abs(r.Pay()-want) > 1e-9 || r.Prior != 0 {
			t.Errorf("rung %d: %+v pays %v, not %v", i, r, r.Pay(), want)
		}
	}
	if l.At != 5 || !l.Rest || l.Hour != 42 {
		t.Errorf("%+v", l.Ladder)
	}
	again := newTestLadder()
	if again.Recall(*l.Ladder); !slices.Equal(again.Rungs, l.Rungs) {
		t.Errorf("a second restart changes the record: %+v, %+v", again.Rungs, l.Rungs)
	}
}

// While one book has only one side there is no fair price and no quote. A hedge or a
// sale still trades where its side of the book is there.
func TestOneSidedBook(t *testing.T) {
	for _, c := range []struct {
		name           string
		noBids, noAsks string
		bal            core.Balance
		exit           strategy.Exit
		hxmr, perp     float64 // what is left
	}{
		{"HXMR has no bids: the hedge goes", core.HXMR, "", core.Balance{USDC: 1000, HXMR: 1}, strategy.Stay, 1, -1},
		{"HXMR has no asks: the hedge goes", "", core.HXMR, core.Balance{USDC: 1000, HXMR: 1}, strategy.Stay, 1, -1},
		{"perp has no asks: the hedge sells to its bids", "", core.XMR, core.Balance{USDC: 1000, HXMR: 1}, strategy.Stay, 1, -1},
		{"perp has no bids: nobody to hedge with", core.XMR, "", core.Balance{USDC: 1000, HXMR: 1}, strategy.Stay, 1, 0},
		{"HXMR has no asks: the sale goes to its bids", "", core.HXMR, core.Balance{USDC: 1000, HXMR: 1, Perp: -1}, strategy.Flee, 0, 0},
		{"perp has no bids: the sale goes and the short closes", core.XMR, "", core.Balance{USDC: 1000, HXMR: 1, Perp: -1}, strategy.Flee, 0, 0},
		{"HXMR has no bids: nobody to sell to", core.HXMR, "", core.Balance{USDC: 1000, HXMR: 1, Perp: -1}, strategy.Flee, 1, -1},
		// A sale without asks in the perp leaves the short bare. That is worse than
		// waiting, unless the HXMR may become worthless.
		{"perp has no asks: an orderly sale waits", "", core.XMR, core.Balance{USDC: 1000, HXMR: 1, Perp: -1}, strategy.Orderly, 1, -1},
		{"perp has no asks: an urgent sale goes", "", core.XMR, core.Balance{USDC: 1000, HXMR: 1, Perp: -1}, strategy.Urgent, 0, -1},
		{"perp has no asks: a flight goes", "", core.XMR, core.Balance{USDC: 1000, HXMR: 1, Perp: -1}, strategy.Flee, 0, -1},
	} {
		tr := account("main", 1, Steady)
		tr.Bound = true
		w := newWorld(6, tr)
		w.run(1200, nil)
		coins := []string{core.HXMR, core.XMR}
		if c.noBids+c.noAsks == core.XMR {
			coins = []string{core.XMR, core.HXMR}
		}
		second := func() { // the broken book comes first, so no decision ever sees two sides
			w.now += 1000
			for _, coin := range coins {
				b := w.book(w.perp, 3)
				if coin == c.noBids {
					b.Bids = nil
				}
				if coin == c.noAsks {
					b.Asks = nil
				}
				w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: coin, Book: b}})
			}
			w.e.Apply(w.now+300, []core.Event{core.TickEvent{}})
		}
		second()
		if w.e.Market.Problem() != market.OneSided {
			t.Fatalf("%s: %q", c.name, w.e.Market.Problem())
		}
		bal := c.bal
		bal.PerpEntry = w.perp
		tr.Venue.(*paper.Account).Bal = bal
		if c.exit != strategy.Stay {
			w.e.Holds = []Hold{{From: You, Limits: strategy.Limits{Exit: c.exit}}}
		}
		for range 60 {
			second()
			for _, o := range tr.Venue.Open() {
				if o.Tif == core.PostOnly && o.Slot != "x" {
					t.Fatalf("%s: a quote rests: %+v", c.name, o)
				}
			}
		}
		if b := tr.Venue.Balance(); math.Abs(b.HXMR-c.hxmr) > 1e-9 || math.Abs(b.Perp-c.perp) > 1e-9 {
			t.Errorf("%s: %.5f HXMR and %.3f XMR in the perp are left, want %v and %v", c.name, b.HXMR, b.Perp, c.hxmr, c.perp)
		}
	}
}

// The first perp book after a start may have one side. Without a price the bot must
// not take the hedge for something to close.
func TestOneSidedBookAtTheStart(t *testing.T) {
	tr := account("main", 1, Steady)
	w := newWorld(6, tr)
	tr.Venue.(*paper.Account).Bal = core.Balance{USDC: 1000, HXMR: 1, Perp: -1, PerpEntry: w.perp}
	perp := w.book(w.perp, 3)
	perp.Asks = nil
	for range 5 {
		w.now += 1000
		w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: core.HXMR, Book: w.book(w.perp, 3)}, core.BookEvent{Coin: core.XMR, Book: perp}})
		w.e.Apply(w.now+300, []core.Event{core.TickEvent{}})
	}
	if p := w.e.Market.Problem(); p != "waiting for market data" || len(tr.Venue.Open()) != 0 || tr.Venue.Balance().Perp != -1 {
		t.Fatalf("%q, %+v, %+v", p, tr.Venue.Open(), tr.Venue.Balance())
	}
}

// Without bids or asks for HXMR the losses cannot be judged, but the hedge can.
func TestOneSidedBookAndTheMoneyRules(t *testing.T) {
	tr := account("main", 1, Steady)
	tr.Bound = true
	w := newWorld(6, tr)
	w.e.Main, w.e.Losses = tr, risk.Losses{Day: 0.05, Total: 0.1}
	w.run(1200, nil)
	w.e.Purse.Account(w.now, risk.Money{Budget: 1000, Day: 100, Room: 1}, w.e.Losses) // lost already
	// Little money stands behind the short.
	tr.Venue.(*paper.Account).Bal = core.Balance{USDC: 80, HXMR: 1, Perp: -1, PerpEntry: w.perp}
	spot := w.book(w.perp, 3)
	spot.Asks = nil
	for range 5 {
		w.now += 1000
		w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: core.HXMR, Book: spot}, core.BookEvent{Coin: core.XMR, Book: w.book(w.perp, 3)}})
		w.e.Apply(w.now+300, []core.Event{core.TickEvent{}})
	}
	var got []string
	for _, a := range w.e.Purse.Alarms() {
		got = append(got, a.Key)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"day", "liquidation", "margin"}) || tr.Limits.Exit != strategy.Orderly {
		t.Fatal(got, tr.Limits)
	}
}

func TestScoreLooksBackOneDay(t *testing.T) {
	const hour = 3_600_000
	var s Score
	step := func(h int64, profit, day, total float64) {
		t.Helper()
		if d, all := s.Update(1000*hour+h*hour, profit); math.Abs(d-day) > 1e-9 || math.Abs(all-total) > 1e-9 {
			t.Fatalf("hour %d: day %v total %v, want %v and %v", h, d, all, day, total)
		}
	}
	step(0, 0, 0, 0)
	step(1, 10, 0, 0)
	step(2, 4, 6, 6)
	step(24, 5, 5, 5)
	step(25, 5, 0, 5) // the best hour is a day old
	step(90, 1, 0, 9) // the bot was off for days
	step(91, -2, 3, 12)
}

func TestMarksAreSecretAndStable(t *testing.T) {
	a, b := LiveMark([]byte("one key")), LiveMark([]byte("another key"))
	if a == b || a != LiveMark([]byte("one key")) || len(a) != len(PaperMark) || a == PaperMark {
		t.Fatal(a, b)
	}
}

// With no asks in the perp's book nobody can close a short. An exit that sells the HXMR
// must not open one, and must not sell while one that it already sent is on its way.
func TestAnExitLeavesNoShortThatNobodyCanClose(t *testing.T) {
	for _, exit := range []strategy.Exit{strategy.Orderly, strategy.Urgent, strategy.Flee} {
		tr := account("main", 1, Steady)
		tr.Bound = true
		w := newWorld(6, tr)
		w.run(900, nil)
		perp := w.book(w.perp, 1)
		perp.Asks = nil
		w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: core.XMR, Book: perp}})
		tr.Venue.(*paper.Account).Bal = core.Balance{USDC: 1000, HXMR: 1}
		w.e.Holds = []Hold{{From: You, Limits: strategy.Limits{Exit: exit}}}
		for range 30 {
			w.now += 1000
			w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: core.XMR, Book: perp}, core.BookEvent{Coin: core.HXMR, Book: w.book(w.perp*1.017, 3)}})
			w.e.Apply(w.now+500, []core.Event{core.TickEvent{}})
		}
		if b := tr.Venue.Balance(); b.Perp != 0 || b.HXMR > 0.01 {
			t.Errorf("exit %v: %.4f HXMR and a perp of %.3f", exit, b.HXMR, b.Perp)
		}
	}
}

func TestAnOrderlySaleWaitsForAShortOnItsWay(t *testing.T) {
	tr := account("main", 1, Steady)
	tr.Bound = true
	w := newWorld(6, tr)
	w.run(900, nil)
	w.e.Holds = []Hold{{From: You, Limits: strategy.Limits{Pause: true}}}
	w.run(5, nil) // the quotes are gone
	tr.Venue.(*paper.Account).Bal = core.Balance{USDC: 1000, HXMR: 1}
	w.now += 2000
	w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: core.XMR, Book: w.book(w.perp, 1)}, core.BookEvent{Coin: core.HXMR, Book: w.book(w.perp*1.017, 3)}}) // the hedge leaves
	hedge := find(tr.Venue.Open(), "h")
	if hedge == nil || hedge.Side != core.Sell {
		t.Fatalf("no hedge on its way: %+v", tr.Venue.Open())
	}
	// Its asks go, and a person stops the bot before the short has arrived.
	perp := w.book(w.perp, 1)
	perp.Asks = nil
	w.e.Holds = []Hold{{From: You, Limits: strategy.Limits{Exit: strategy.Orderly}}}
	w.e.Apply(w.now+150, []core.Event{core.BookEvent{Coin: core.XMR, Book: perp}})
	if o := find(tr.Venue.Open(), "x"); o != nil {
		t.Fatalf("sells while a short is on its way: %+v", o)
	}
}
