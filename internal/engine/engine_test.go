package engine

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/paper"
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
	w = core.Order{Slot: "b1", Coin: core.HXMR, Side: core.Buy, Px: 300, Sz: 0.3}
	if !tr.fit(&w, open, bal) || w.Sz != 0.1 {
		t.Fatalf("bids %v with 30 dollars", w.Sz)
	}
	open[0].Sz = 0.49
	w = core.Order{Slot: "a0", Coin: core.HXMR, Side: core.Sell, Px: 355.9, Sz: 0.4215}
	if tr.fit(&w, open, bal) {
		t.Fatal("too little is left for an order")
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

// A small loss at every distance must stop the bot too. The history from before release
// once kept it trading while every rung lost up to 48 bps of the budget a day.
func TestLadderRestsWhenNothingPaysLately(t *testing.T) {
	for _, loss := range []float64{2, 10, 40} { // bps of the budget a day
		w := newWorld(8)
		w.run(1200, nil)
		l := NewLadder(Steady, func(i int, p strategy.Params) *Trader { return account("rung", byte(10+i), p) })
		w.now += 3_600_000
		l.Step(w.now, w.e.Market)
		hours := 0
		for ; hours < 24*14 && !l.Rest; hours++ {
			w.now += 3_600_000
			for _, tr := range l.Traders {
				tr.Ledger.Capture -= loss / 24 / 1e4 * Steady.Budget
			}
			l.Step(w.now, w.e.Market)
		}
		if !l.Rest || hours > 72 {
			t.Fatalf("losing %v bps a day everywhere: rest %v after %d hours, %+v", loss, l.Rest, hours, l.Rungs)
		}
	}
}

// A distance that loses lately must not keep the bot because it paid before release,
// while another distance pays now.
func TestLadderLeavesADistanceThatLosesLately(t *testing.T) {
	w := newWorld(8)
	w.run(1200, nil)
	l := NewLadder(Steady, func(i int, p strategy.Params) *Trader { return account("rung", byte(10+i), p) })
	start := l.At
	w.now += 3_600_000
	l.Step(w.now, w.e.Market)
	for range 24 * 6 {
		w.now += 3_600_000
		for i, tr := range l.Traders {
			bps := 5.0 // a day, at the nearest distance only
			if i != 0 {
				bps = -20
			}
			tr.Ledger.Capture += bps / 24 / 1e4 * Steady.Budget
		}
		l.Step(w.now, w.e.Market)
	}
	if l.Rest || l.At >= start {
		t.Fatalf("at rung %d of %d, rest %v: %+v", l.At, start, l.Rest, l.Rungs)
	}
	// It starts again only once a rung has paid clearly, and lately.
	for range 24 * 6 {
		w.now += 3_600_000
		for _, tr := range l.Traders {
			tr.Ledger.Capture -= 30.0 / 24 / 1e4 * Steady.Budget
		}
		l.Step(w.now, w.e.Market)
	}
	if !l.Rest {
		t.Fatalf("trades on although every rung loses: %+v", l.Rungs)
	}
	for range 24 * 2 {
		w.now += 3_600_000
		for _, tr := range l.Traders {
			tr.Ledger.Capture += 1.0 / 24 / 1e4 * Steady.Budget
		}
		l.Step(w.now, w.e.Market)
	}
	if !l.Rest {
		t.Fatalf("starts again on 1 bps a day after a month of losses: %+v", l.Rungs)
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
