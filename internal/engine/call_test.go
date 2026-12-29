package engine

import (
	"math"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/paper"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

var testRule = CallRule{Premium: 30, Cool: 8 * 3_600_000, Delay: 2 * 3_600_000, Way: 20 * 60_000}

// calm is a world in which HXMR trades at a steady premium, nobody trades and Wagyu's
// bridge is open.
func calm(prem float64, traders ...*Trader) *world {
	w := newWorld(1, traders...)
	w.e.Market.Seed(prem)
	w.still(prem, 900)
	return w
}

// still runs seconds in which the premium does not move.
func (w *world) still(prem float64, seconds int) {
	for range seconds {
		w.now += 1000
		mid := w.perp * (1 + prem/1e4)
		w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: core.XMR, Book: w.book(w.perp, 1)}, core.BookEvent{Coin: core.HXMR, Book: w.book(mid, 6)},
			core.BridgeEvent{CanDeposit: true, CanWithdraw: true}, core.TickEvent{}})
	}
}

// ready returns a market and a trader that call for Monero.
func ready(t *testing.T) (*world, *Trader) {
	t.Helper()
	tr := account("main", 1, Steady)
	w := calm(60, tr)
	if p := w.e.Market.Problem(); p != "" || tr.Limits != (strategy.Limits{}) {
		t.Fatalf("%q %+v", p, tr.Limits)
	}
	tr.Venue.(*paper.Account).Bal = core.Balance{USDC: 1000}
	return w, tr
}

// judge gives a fresh call the time to settle after a start and returns it.
func judge(w *world, tr *Trader) *Call {
	c := &Call{}
	for _, at := range []int64{w.now, w.now + settle} {
		c.Step(at, w.e.Market, tr, testRule, true)
	}
	return c
}

func TestCallAtItsBorders(t *testing.T) {
	bal := func(tr *Trader) *core.Balance { return &tr.Venue.(*paper.Account).Bal }
	for _, c := range []struct {
		name   string
		change func(*world, *Trader)
		stands bool
	}{
		{"as it is", func(*world, *Trader) {}, true},
		{"usual premium at the threshold", func(w *world, _ *Trader) { w.e.Market.Slow = 30 }, true},
		{"usual premium below it", func(w *world, _ *Trader) { w.e.Market.Slow = 29.9 }, false},
		{"premium of the last minute at it", func(w *world, _ *Trader) { w.e.Market.Fast = 30 }, true},
		{"premium of the last minute below it", func(w *world, _ *Trader) { w.e.Market.Fast = 29.9 }, false},
		{"almost one order of HXMR", func(w *world, tr *Trader) { bal(tr).HXMR = 149 / w.e.Market.Worth() }, true},
		{"one order of HXMR", func(w *world, tr *Trader) { bal(tr).HXMR = 151 / w.e.Market.Worth() }, false},
		{"a pause", func(_ *world, tr *Trader) { tr.Limits.Pause = true }, false},
		{"no buying", func(_ *world, tr *Trader) { tr.Limits.NoBids = true }, false},
		{"careful", func(_ *world, tr *Trader) { tr.Limits.Shrink = 0.5 }, false},
		{"a sale", func(_ *world, tr *Trader) { tr.Limits.Exit = strategy.Orderly }, false},
		{"deposits are off", func(w *world, _ *Trader) { w.e.Market.Bridge.CanDeposit = false }, false},
		{"withdrawals alone are off", func(w *world, _ *Trader) { w.e.Market.Bridge.CanWithdraw = false }, true},
		{"terms of ten minutes ago", func(w *world, _ *Trader) { w.e.Market.BridgeAt = w.e.Market.Now - termsOld }, true},
		{"older terms", func(w *world, _ *Trader) { w.e.Market.BridgeAt = w.e.Market.Now - termsOld - 1 }, false},
		{"the bridge takes no less than the room", func(w *world, _ *Trader) { w.e.Market.Bridge.MinXMR = 1 }, true},
		{"the bridge takes no less than more than the room", func(w *world, _ *Trader) { w.e.Market.Bridge.MinXMR = 2 }, false},
		{"a fee on deposits", func(w *world, _ *Trader) { w.e.Market.Bridge.DepositFee = 0.02 }, false},
		{"no terms", func(w *world, _ *Trader) { w.e.Market.Bridge = nil }, false},
		{"one-sided book", func(w *world, _ *Trader) { w.e.Market.Spot.Bids = nil }, false},
		{"little USDC, enough", func(_ *world, tr *Trader) { bal(tr).USDC = 150 }, true},
		{"too little USDC", func(_ *world, tr *Trader) { bal(tr).USDC = 60 }, false},
		{"a budget whose limit is below the least call", func(_ *world, tr *Trader) { tr.Params.Budget = 240 }, false},
	} {
		w, tr := ready(t)
		c.change(w, tr)
		if got := judge(w, tr).Stands(); got != c.stands {
			t.Errorf("%s: stands %v, want %v", c.name, got, c.stands)
		}
		if c.name == "one-sided book" && w.e.Market.Problem() != market.OneSided {
			t.Fatal(w.e.Market.Problem())
		}
	}
}

// A call that stands ends later than one would begin, or a dip of a minute would take it
// from somebody who is about to send.
func TestCallThatStandsEndsLater(t *testing.T) {
	bal := func(tr *Trader) *core.Balance { return &tr.Venue.(*paper.Account).Bal }
	for _, c := range []struct {
		name   string
		change func(*world, *Trader)
		stands bool
	}{
		{"half of the usual premium", func(w *world, _ *Trader) { w.e.Market.Slow = 15 }, true},
		{"less than that", func(w *world, _ *Trader) { w.e.Market.Slow = 14.9 }, false},
		{"half of the premium of the last minute", func(w *world, _ *Trader) { w.e.Market.Fast = 15 }, true},
		{"less than that", func(w *world, _ *Trader) { w.e.Market.Fast = 14.9 }, false},
		{"one order of HXMR", func(w *world, tr *Trader) { bal(tr).HXMR = 151 / w.e.Market.Worth() }, true},
		{"room for less than the least call", func(w *world, tr *Trader) { bal(tr).HXMR = 305 / w.e.Market.Worth() }, false},
		{"careful", func(_ *world, tr *Trader) { tr.Limits.Shrink = 0.5 }, false},
		{"deposits are off", func(w *world, _ *Trader) { w.e.Market.Bridge.CanDeposit = false }, false},
		{"old terms", func(w *world, _ *Trader) { w.e.Market.BridgeAt = w.e.Market.Now - termsOld - 1 }, false},
	} {
		w, tr := ready(t)
		call := judge(w, tr)
		c.change(w, tr)
		call.Step(w.now+settle+1000, w.e.Market, tr, testRule, true)
		if call.Stands() != c.stands || call.Made != 1 {
			t.Errorf("%s: stands %v, want %v", c.name, call.Stands(), c.stands)
		}
	}
}

func TestCallAsksForNoMoreThanItCanHedge(t *testing.T) {
	w, tr := ready(t)
	m, a := w.e.Market, tr.Venue.(*paper.Account)
	// The room below the limit of 400 dollars, in whole hundredths.
	full := judge(w, tr).XMR
	if want := math.Floor(400/m.Worth()*100) / 100; full != want {
		t.Fatalf("%v, want %v", full, want)
	}
	a.Bal.HXMR = 0.3
	if x := judge(w, tr).XMR; math.Abs(x-(full-0.3)) > 0.0101 {
		t.Fatalf("with 0.3 HXMR: %v of %v", x, full)
	}
	// A short that is open already, and little money behind it.
	a.Bal = core.Balance{USDC: 200, HXMR: 0.2, Perp: -0.2, PerpEntry: m.Price()}
	x := judge(w, tr).XMR
	if x <= 0 || x >= full-0.2 {
		t.Fatal(x)
	}
	hedged := func(x float64) float64 {
		b := a.Bal
		b.HXMR, b.Perp = b.HXMR+x, -(b.HXMR + x)
		return Room(b, m.Price())
	}
	if hedged(x) < hedgeRoom || hedged(x+0.02) >= hedgeRoom {
		t.Fatalf("room %v with %v, %v with more", hedged(x), x, hedged(x+0.02))
	}
}

func TestCallEndsAndWaits(t *testing.T) {
	w, tr := ready(t)
	c := judge(w, tr)
	begun, start := c.At, c.At
	step := func(at int64, ok bool, made int) {
		t.Helper()
		c.Step(start+at, w.e.Market, tr, testRule, true)
		if c.Stands() != ok || c.Made != made {
			t.Fatalf("after %d ms: stands %v, made %d", at, c.Stands(), c.Made)
		}
	}
	w.e.Market.Fast = 10
	step(1000, false, 1) // withdrawn
	w.e.Market.Fast = 60
	step(2000, false, 1) // and no new one so soon
	step(testRule.Cool-1, false, 1)
	step(testRule.Cool, true, 2)
	if c.At == begun {
		t.Fatal(c.At)
	}
	start = c.At
	step(testRule.Cool-1, true, 2)
	step(testRule.Cool, false, 2) // it stands for so long at most
	step(testRule.Cool+1000, true, 3)

	// While Monero is on its way, or calls are not allowed, there is none.
	start = c.At + testRule.Cool + 1000
	c.Coming = true
	c.Withdraw()
	step(0, false, 3)
	c.Coming = false
	c.Step(start, w.e.Market, tr, testRule, false)
	if c.Stands() {
		t.Fatal("not allowed")
	}
	step(0, true, 4)
}

// A call from before a restart is neither shown nor ended until the bot sees the market
// again.
func TestCallAfterARestart(t *testing.T) {
	w, tr := ready(t)
	c := judge(w, tr)
	again := Call{At: c.At, XMR: c.XMR, Made: c.Made}
	blind := market.New()
	again.Step(w.now+2000, blind, tr, testRule, true)
	if again.Stands() || again.XMR == 0 {
		t.Fatalf("%+v", again)
	}
	tr.Limits.Pause = true // the alarm about the missing data takes a moment to end
	again.Step(w.now+3000, w.e.Market, tr, testRule, true)
	tr.Limits.Pause = false
	again.Step(w.now+3000+settle, w.e.Market, tr, testRule, true)
	if !again.Stands() || again.Made != 1 || again.At != c.At {
		t.Fatalf("%+v", again)
	}
}

// unsure is an account that is read again: what it holds is not certain.
type unsure struct {
	*paper.Account
	ready bool
}

func (u *unsure) Ready() bool { return u.ready }

func TestCallOfAnAccountThatIsReadAgain(t *testing.T) {
	for name, change := range map[string]func(*world, *Trader){
		"a pause":          func(_ *world, tr *Trader) { tr.Limits.Pause = true },
		"deposits are off": func(w *world, _ *Trader) { w.e.Market.Bridge.CanDeposit = false },
		"old terms":        func(w *world, _ *Trader) { w.e.Market.BridgeAt = w.e.Market.Now - termsOld - 1 },
		"a discount":       func(w *world, _ *Trader) { w.e.Market.Fast = -300 },
	} {
		w, tr := ready(t)
		u := &unsure{tr.Venue.(*paper.Account), true}
		tr.Venue = u
		c := judge(w, tr)
		asked := c.XMR
		step := func() { c.Step(w.now+2*settle, w.e.Market, tr, testRule, true) }
		u.ready = false
		step()
		if c.Stands() || c.XMR != asked {
			t.Fatalf("%s: a call that is not certain is shown or lost: %+v", name, c)
		}
		u.ready = true
		step()
		if !c.Stands() || c.Made != 1 {
			t.Fatalf("%s: %+v", name, c)
		}
		u.ready = false
		change(w, tr)
		step()
		if c.XMR != 0 {
			t.Errorf("%s: the call goes on", name)
		}
	}
}

func TestNoBidsWhileMoneroIsOnItsWay(t *testing.T) {
	w, twin := twins(60)
	w.e.CallTwin, w.e.Rule = twin, testRule
	bids := func(tr *Trader) (n int) {
		for _, o := range tr.Venue.Open() {
			if o.Coin == core.HXMR && o.Side == core.Buy {
				n++
			}
		}
		return n
	}
	w.still(60, 30)
	if !twin.Call.Stands() || bids(twin.Trader) != bids(twin.Alone) || bids(twin.Alone) == 0 {
		t.Fatalf("stands %v, %d bids with a call, %d without", twin.Call.Stands(), bids(twin.Trader), bids(twin.Alone))
	}
	twin.Sent, twin.SentAt = 0.2, w.now
	w.still(60, 10)
	if twin.Call.Stands() || bids(twin.Trader) != 0 || bids(twin.Alone) == 0 {
		t.Fatalf("stands %v, %d bids while Monero is on its way", twin.Call.Stands(), bids(twin.Trader))
	}
	twin.SentAt -= testRule.Way
	w.still(60, 10)
	if twin.Followed != 1 || twin.Sent != 0 || bids(twin.Trader) == 0 {
		t.Fatalf("%+v, %d bids after it arrived", twin, bids(twin.Trader))
	}
}

func TestCallAfterTheClockWasSetBack(t *testing.T) {
	w, tr := ready(t)
	c := judge(w, tr)
	at := c.At - 24*3_600_000 // it was a day fast
	c.Step(at, w.e.Market, tr, testRule, true)
	if c.Stands() || c.At != at {
		t.Fatalf("%+v", c)
	}
	c.Step(at+testRule.Cool, w.e.Market, tr, testRule, true)
	if !c.Stands() || c.Made != 2 {
		t.Fatalf("%+v", c)
	}
}

// While the computer sleeps the terms of the bridge grow old. That says nothing about the
// call, so it waits for new ones.
func TestCallAfterASleep(t *testing.T) {
	w, twin := twins(60)
	w.e.CallTwin, w.e.Rule, w.e.Own, w.e.Main = twin, testRule, &Call{}, twin.Trader
	w.still(60, 20)
	at := twin.Call.At
	if !twin.Call.Stands() {
		t.Fatal("no call")
	}
	w.e.Apply(w.now, []core.Event{core.PowerEvent{Sleeping: true}})
	w.now += 3_600_000
	w.e.Apply(w.now, []core.Event{core.PowerEvent{}, core.TickEvent{}})
	if twin.Call.Stands() || twin.Call.XMR == 0 {
		t.Fatalf("judged before anything is known: %+v", twin.Call)
	}
	for range 5 { // the prices are back before the terms
		w.now += 1000
		w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: core.XMR, Book: w.book(w.perp, 1)},
			core.BookEvent{Coin: core.HXMR, Book: w.book(w.perp*1.006, 6)}, core.TickEvent{}})
	}
	w.still(60, 20)
	if !twin.Call.Stands() || twin.Call.At != at || twin.Call.Made != 1 {
		t.Fatalf("%+v", twin.Call)
	}
}

// twins returns a world with the two paper accounts that the calls are measured with.
func twins(prem float64) (*world, *CallTwin) {
	alone, called := account("alone", 1, Steady), account("calls", 2, Steady)
	w := calm(prem, alone, called)
	return w, &CallTwin{Trader: called, Alone: alone}
}

func TestMoneroThatArrivesIsNoProfit(t *testing.T) {
	for _, prem := range []float64{50, -50} {
		w, twin := twins(prem)
		m, tr := w.e.Market, twin.Trader
		before, put := tr.Score.Profit(tr.Equity(m)), tr.Score.USD
		if !tr.Receive(m, 1) {
			t.Fatal("a paper account can get HXMR")
		}
		if d := tr.Score.Profit(tr.Equity(m)) - before; math.Abs(d) > 1e-6 {
			t.Errorf("premium %v: profit jumps by %v", prem, d)
		}
		if d := tr.Score.USD - put; math.Abs(d-m.Worth()) > 1e-6 {
			t.Errorf("premium %v: %v counts as put in", prem, d)
		}
		w.still(prem, 60)
		if d := tr.Score.Profit(tr.Equity(m)) - tr.Ledger.Total(); math.Abs(d) > 1e-6 {
			t.Errorf("premium %v: the parts miss the profit by %v", prem, d)
		}
	}
}

// After a start the Monero that was on its way may be due before there is a price. Booked
// then it would be worth nothing, and the first price would make all of it profit.
func TestTheTwinReceivesOnlyWithAPrice(t *testing.T) {
	a, b := account("calls", 4, Steady), account("alone", 3, Steady)
	for _, tr := range []*Trader{a, b} {
		tr.Score.USD = Steady.Budget
	}
	w := newWorld(1, a, b)
	twin := &CallTwin{Trader: a, Alone: b, Sent: 1, SentAt: w.now - testRule.Way, Followed: 4}
	w.e.CallTwin, w.e.Rule = twin, testRule
	w.e.Apply(w.now, []core.Event{core.TickEvent{}})
	// The perp's price alone does not say what HXMR is worth.
	w.now += 1000
	w.e.Apply(w.now, []core.Event{core.BookEvent{Coin: core.XMR, Book: w.book(w.perp, 1)}, core.TickEvent{}})
	if twin.Sent != 1 {
		t.Fatalf("it has arrived without a price: %+v %+v", twin, a.Venue.Balance())
	}
	w.e.Market.Seed(60)
	w.still(60, 900)
	if d := a.Score.Profit(a.Equity(w.e.Market)) - a.Ledger.Total(); twin.Followed != 5 || math.Abs(d) > 1e-6 {
		t.Fatalf("followed %d, and %v of the deposit counts as profit", twin.Followed, d)
	}
}

func TestTheTwinSendsLate(t *testing.T) {
	w, twin := twins(60)
	m := w.e.Market
	step := func(at int64) { twin.Step(w.now+at, m, testRule, true) }
	step(0)
	step(settle)
	if !twin.Call.Stands() {
		t.Fatal("no call")
	}
	at := settle + testRule.Delay
	step(at - 1)
	if twin.Followed != 0 {
		t.Fatal("too early")
	}
	xmr := twin.Call.XMR
	step(at)
	if twin.Sent != xmr || twin.Call.Stands() || twin.Followed != 0 || twin.Trader.Venue.Balance().HXMR != 0 {
		t.Fatalf("not on its way: %+v", twin)
	}
	// It arrives some blocks later, whatever the premium does meanwhile.
	m.Fast = -300
	step(at + testRule.Way - 1)
	if twin.Followed != 0 {
		t.Fatal("it arrives too early")
	}
	m.Fast = 60
	step(at + testRule.Way)
	if twin.Followed != 1 || twin.XMR != xmr || twin.Sent != 0 || twin.Trader.Venue.Balance().HXMR != xmr {
		t.Fatalf("%+v", twin)
	}
	// What the premium was worth on arrival is what has been earned so far.
	want := xmr * (m.Worth() - m.Price())
	if math.Abs(twin.Premium-want) > 1e-9 || math.Abs(twin.Earned(m)-want) > 1e-6 || want < 1 {
		t.Fatalf("premium %v, earned %v, want %v", twin.Premium, twin.Earned(m), want)
	}

	// A call that is gone is not followed, also when the premium is back by then.
	w, twin = twins(60)
	m = w.e.Market
	step(0)
	step(settle)
	m.Fast = 0
	step(settle + 3_600_000)
	m.Fast = 60
	step(at)
	if twin.Followed != 0 || twin.Trader.Venue.Balance().HXMR != 0 || twin.Earned(m) != 0 {
		t.Fatalf("%+v", twin)
	}
}

func TestOnlyProvenCallsReachTheUser(t *testing.T) {
	w, twin := twins(60)
	main := account("live", 3, Steady)
	w.e.Traders = append(w.e.Traders, main)
	w.e.Main, w.e.Live, w.e.Asks, w.e.CallTwin, w.e.Own = main, true, true, twin, &Call{}
	stands := func(want bool, when string) {
		t.Helper()
		w.e.Own.At, w.e.Own.XMR = 0, 0 // or the pause between calls would hide it
		w.still(60, 20)
		if w.e.Own.Stands() != want {
			t.Fatalf("%s: stands %v", when, w.e.Own.Stands())
		}
	}
	twin.Followed, twin.Premium = Proof-1, 100
	stands(false, "four followed")
	twin.Followed = Proof
	stands(true, "proven")
	twin.Premium = 0
	stands(false, "nothing earned")
	twin.Premium = 100
	w.e.Asks = false
	stands(false, "calls are off")
	w.e.Asks, w.e.Live = true, false
	stands(false, "paper money")
	w.e.Live = true
	stands(true, "all there")

	// Holds of the agent and the news end the user's call, and not the twin's.
	main.Supervised = true
	for _, from := range []string{Agent, News, You} {
		main.Bound = true
		w.e.Holds = []Hold{{From: from, Limits: strategy.Limits{Wider: 0.5, Shrink: 0.5}}}
		stands(false, from+" holds the bot back")
	}
	w.e.Holds = nil
	stands(true, "no hold")
	w.e.Guard.Latch(w.now, "test", "Something is wrong.", strategy.Limits{NoBids: true})
	stands(false, "an alarm")
	w.e.Guard.Clear(w.now)
	stands(true, "cleared")
	w.e.Purse.Latch(w.now, "test", "Something is wrong.", strategy.Limits{NoBids: true})
	main.Bound = true
	stands(false, "an alarm about the money")
	w.e.Purse.Clear(w.now)
	l := NewLadder(Steady, func(i int, p strategy.Params) *Trader { return account("rung", byte(10+i), p) })
	w.e.Ladder, main.Follows = l, true
	stands(true, "the ladder trades")
	l.Rest, l.Hour = true, w.now/3_600_000
	stands(false, "the ladder rests")
}

// The same events give the same calls.
func TestCallsReplayExactly(t *testing.T) {
	run := func() (CallTwin, float64) {
		alone, called := account("alone", 1, Steady), account("calls", 2, Steady)
		w := newWorld(5, alone, called)
		w.e.Market.Seed(60)
		twin := &CallTwin{Trader: called, Alone: alone}
		w.e.CallTwin, w.e.Rule = twin, CallRule{Premium: 30, Cool: 3_600_000, Delay: 20_000, Way: 10_000}
		for range 6 * 3600 {
			w.second(func() {
				w.prem += 0.3 // HXMR stays above Monero
				w.e.Apply(w.now+400, []core.Event{core.BridgeEvent{CanDeposit: true, CanWithdraw: true}})
			})
		}
		out := *twin
		out.Trader, out.Alone = nil, nil
		return out, twin.Earned(w.e.Market)
	}
	a, x := run()
	b, y := run()
	if a != b || x != y {
		t.Fatalf("%+v %v\n%+v %v", a, x, b, y)
	}
	if a.Followed == 0 {
		t.Fatalf("too little happened to prove anything: %+v", a)
	}
}
