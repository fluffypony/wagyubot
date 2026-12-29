package live

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

const user = "0x00000000000000000000000000000000000a11ce"

// rig is the whole live path: a real WebSocket feed, real signing and HTTP, the
// engine and the books, against the fake exchange. Time runs faster than in reality.
type rig struct {
	t    *testing.T
	x    *fakehl.Exchange
	e    *engine.Engine
	main *engine.Trader
	acc  *Account
	wire *Wire
	in   chan feed.Raw
	ctx  context.Context
	stop context.CancelFunc
}

func start(t *testing.T, seed uint64, p strategy.Params, prepare func(*fakehl.Exchange, *fakehl.Account)) *rig {
	t.Helper()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if os.Getenv("VERBOSE") != "" {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	}
	actionLife, pause, answerBy, fillBy, checkEvery = 300*time.Millisecond, 100*time.Millisecond, 3000, 700, 1000
	x := fakehl.New(seed)
	key, err := hl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	a := x.AddUser(user, key.Address(), 1000)
	if prepare != nil {
		prepare(x, a)
	}
	ctx, stop := context.WithCancel(context.Background())
	r := &rig{t: t, x: x, in: make(chan feed.Raw, 10_000), ctx: ctx, stop: stop}
	post := func(m feed.Raw) {
		select {
		case r.in <- m:
		case <-ctx.Done():
		}
	}
	g := strategy.Grids{Spot: x.Spot, Perp: x.Perp}
	mark := engine.LiveMark([]byte("test"))
	r.wire = NewWire(ctx, hl.NewClient(x.URL), key, user, g, mark, post)
	r.acc = New(r.wire, Memory{Since: time.Now().UnixMilli(), Paid: time.Now().UnixMilli()})
	r.e = engine.New()
	r.e.Live = true
	r.e.Market.Recall(market.Memory{Slow: 0, Variance: 4, Samples: 180})
	r.main = engine.NewTrader("main", 1, p, r.acc, g)
	r.main.Mark = mark
	r.main.StartAt(uint64(time.Now().UnixMicro()))
	r.main.Bound = true
	r.e.Main, r.e.Traders = r.main, []*engine.Trader{r.main}
	go feed.Hyperliquid(ctx, x.WS(), user, nil, post)
	go func() {
		for ctx.Err() == nil {
			x.Step()
			time.Sleep(30 * time.Millisecond)
		}
	}()
	t.Cleanup(func() {
		stop()
		r.wire.Wait()
		x.Close()
	})
	return r
}

// run plays for a time and calls each after every message.
func (r *rig) run(d time.Duration, each func()) {
	end := time.After(d)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		var m feed.Raw
		select {
		case <-end:
			return
		case m = <-r.in:
		case <-tick.C:
			m = feed.Raw{T: time.Now().UnixMilli(), Src: "tick"}
		}
		if err := r.e.Step(m); err != nil {
			r.t.Fatalf("%s: %v", m.Src, err)
		}
		if each != nil {
			each()
		}
	}
}

// until plays until something is true.
func (r *rig) until(what string, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(time.Minute); !ok(); r.run(100*time.Millisecond, nil) {
		if time.Now().After(end) {
			var a fakehl.Account
			r.x.See(user, func(x *fakehl.Account) { a = *x })
			r.t.Fatalf("waited in vain for %s. We think %+v with %+v, the exchange has USDC %.4f HXMR %.8f perp %.3f and %d orders. Ready %v, problem %q, %+v",
				what, r.acc.Balance(), r.acc.Open(), a.USDC, a.HXMR, a.Perp, len(a.Orders), r.acc.Ready(), r.e.Market.Problem(), r.main.Ledger)
		}
	}
}

// quiet waits until no order is left, here and at the exchange.
func (r *rig) quiet() {
	r.t.Helper()
	r.until("the end of all orders", func() (none bool) {
		r.x.See(user, func(a *fakehl.Account) { none = len(a.Orders) == 0 })
		return none && len(r.acc.Open()) == 0
	})
}

func (r *rig) same(what string) {
	r.t.Helper()
	r.until("the books of the exchange "+what, func() (ok bool) {
		b := r.acc.Balance()
		r.x.See(user, func(a *fakehl.Account) {
			ok = math.Abs(a.USDC-b.USDC) < 0.01 && math.Abs(a.HXMR-b.HXMR) < 1e-7 && math.Abs(a.Perp-b.Perp) < 1e-9
		})
		return ok
	})
}

func (r *rig) explained() {
	r.t.Helper()
	profit := r.main.Score.Profit(r.main.Equity(r.e.Market))
	if d := profit - r.main.Ledger.Total(); math.Abs(d) > 0.01 {
		r.t.Fatalf("the ledger misses %.4f USD of the profit %.4f: %+v", d, profit, r.main.Ledger)
	}
}

// mostHXMR: a change of an order sets its full size again. When part of the order was
// filled while the change was on its way, that part comes on top. So the cap of 400
// can be passed by one order of 150, until the next decision takes it back.
const mostHXMR = (400 + 150) * 1.02

func eager() strategy.Params {
	p := engine.Steady
	p.Edge, p.Give, p.Step = 1, 0, 2
	return p
}

func TestLiveOnACalmExchange(t *testing.T) {
	r := start(t, 1, eager(), nil)
	answerBy, fillBy, checkEvery = 30_000, 30_000, 10_000 // this computer may be slow, but nothing gets lost
	r.until("a fill", func() bool { return r.main.Ledger.Fills > 0 })
	begun := r.acc.Resyncs
	r.until("fills and hedges", func() bool { return r.main.Ledger.Fills >= 10 && r.main.Ledger.Hedges >= 5 })
	r.x.Fund(0.0005)
	r.run(3*time.Second, nil)
	cancels := func() (n int) {
		r.x.See(user, func(*fakehl.Account) { n = r.x.Actions["cancelByCloid"] })
		return n
	}
	r.x.SetStill(true) // or the last order may be filled before it is taken down
	r.until("an order", func() bool { return len(r.acc.Open()) > 0 })
	before := cancels()
	r.e.Holds = []engine.Hold{{From: engine.You, Limits: strategy.Limits{Pause: true}}}
	r.quiet()
	r.run(time.Second, nil)
	r.same("after a quiet end")
	if n := r.acc.Resyncs - begun; n != 0 {
		t.Fatalf("read the account again %d times without a reason", n)
	}
	// An order that nobody took down is filled later, and then all is quiet too.
	if cancels() == before {
		t.Fatal("no order was taken down")
	}
	r.explained()
	if r.x.MaxHXMR > mostHXMR {
		t.Fatalf("held %.0f USD of HXMR, the cap is 400", r.x.MaxHXMR)
	}
	t.Logf("%d fills, %d hedges, actions %v, equity %.2f", r.main.Ledger.Fills, r.main.Ledger.Hedges, r.x.Actions, r.main.Equity(r.e.Market))
}

func TestLiveRestart(t *testing.T) {
	// The bot died while it had two orders on the exchange, one of which was filled
	// since. It must take the other down, book the fill and count no old money as profit.
	var before int64
	r := start(t, 5, eager(), func(x *fakehl.Exchange, a *fakehl.Account) {
		before = time.Now().UnixMilli() - 1000
		a.HXMR = 0.5
		id := func(slot byte, n string) string {
			return engine.LiveMark([]byte("test")) + "01" + string("0123456789abcdef"[slot>>4]) + string("0123456789abcdef"[slot&15]) + "0000" + n
		}
		a.Orders = []*fakehl.Order{
			{Oid: 1, Cloid: id('b', "0000000000000001"), Coin: core.HXMR, Side: core.Buy, Px: 351, Sz: 0.2, Orig: 0.2}, // will fill at once
			{Oid: 2, Cloid: id('a', "0000000000000002"), Coin: core.HXMR, Side: core.Sell, Px: 390, Sz: 0.2, Orig: 0.2},
			{Oid: 3, Cloid: "0x11", Coin: core.HXMR, Side: core.Buy, Px: 200, Sz: 0.2, Orig: 0.2}, // not ours
		}
	})
	r.acc.since, r.acc.paid = before, before
	r.e.Holds = []engine.Hold{{From: engine.You, Limits: strategy.Limits{Pause: true}}}
	r.run(3*time.Second, nil)
	r.same("after a restart")
	r.explained()
	r.x.See(user, func(a *fakehl.Account) {
		if len(a.Orders) != 1 || a.Orders[0].Oid != 3 {
			t.Fatalf("only the stranger's order may stay: %+v", a.Orders)
		}
	})
	if r.main.Ledger.Fills != 1 {
		t.Fatalf("booked %d fills from the time it was away", r.main.Ledger.Fills)
	}
	if r.main.Score.USD < 1000 {
		t.Fatalf("%+v", r.main.Score)
	}
}

// A large account has a dead man's switch. A clean end takes it back, or it would
// cancel the orders that the user places afterwards.
func TestLiveACleanEndRemovesTheSwitch(t *testing.T) {
	r := start(t, 1, eager(), func(x *fakehl.Exchange, _ *fakehl.Account) {
		x.Hand(user, core.XMR, core.Buy, 350, 1500)
		x.Hand(user, core.XMR, core.Sell, 350, 1500)
	})
	at := func() (ms int64) {
		r.x.See(user, func(a *fakehl.Account) { ms = a.Switch })
		return ms
	}
	r.until("the switch", func() bool { return at() > time.Now().UnixMilli() })
	if err := r.wire.Clear(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.wire.Check() // one that was late must not set it again
	r.wire.Wait()
	if at() != 0 {
		t.Fatal("the switch is still set")
	}
}

// Before a sleep the switch goes, so that it does not fire while the computer sleeps.
// After waking the next look at the account sets it again.
func TestLiveTheSwitchRestsDuringASleep(t *testing.T) {
	r := start(t, 1, eager(), func(x *fakehl.Exchange, _ *fakehl.Account) {
		x.Hand(user, core.XMR, core.Buy, 350, 1500)
		x.Hand(user, core.XMR, core.Sell, 350, 1500)
	})
	at := func() (ms int64) {
		r.x.See(user, func(a *fakehl.Account) { ms = a.Switch })
		return ms
	}
	r.until("the switch", func() bool { return at() > time.Now().UnixMilli() })
	r.wire.Wait()
	r.wire.Unarm(r.ctx)
	r.wire.arm(r.ctx, 0) // the end of a check that began before the sleep
	if at() != 0 {
		t.Fatal("the switch is still set")
	}
	// The computer waits only so long, also when a check holds the switch.
	r.wire.switching.Lock()
	soon, stop := context.WithTimeout(r.ctx, 50*time.Millisecond)
	defer stop()
	began := time.Now()
	r.wire.Unarm(soon)
	if time.Since(began) > time.Second {
		t.Fatal("it waited for the check")
	}
	r.wire.switching.Unlock()
	r.wire.Check()
	r.wire.Wait()
	if at() <= time.Now().UnixMilli() {
		t.Fatal("the switch did not come back")
	}
}

// A run that crashed leaves its switch behind. The next one takes it back when it ends,
// even if it never set one itself.
func TestLiveACleanEndRemovesTheSwitchOfACrash(t *testing.T) {
	r := start(t, 1, eager(), nil)
	set := func(ms int64) { r.x.See(user, func(a *fakehl.Account) { a.Switch = ms }) }
	set(time.Now().Add(time.Minute).UnixMilli())
	if err := r.wire.Clear(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.x.See(user, func(a *fakehl.Account) {
		if a.Switch != 0 {
			t.Fatal("the switch is still set")
		}
	})
}

// noted is an exchange that says nothing either, and remembers what it was asked.
type noted struct {
	silent
	acts []core.Action
}

func (n *noted) Act(acts []core.Action) { n.acts = acts }

// An offer that the exchange refused keeps its job for up to a minute, but it holds no
// HXMR. The bot must not wait for it when it has to sell.
func TestASaleDoesNotWaitForARefusedOffer(t *testing.T) {
	now := int64(1_800_000_000_000)
	m := market.New()
	m.Recall(market.Memory{Variance: 9, Samples: 100})
	for _, coin := range []string{core.XMR, core.HXMR} {
		m.Apply(now, core.BookEvent{Coin: coin, Book: core.Book{Time: now, Bids: []core.Level{{Px: 399.9, Sz: 1000}}, Asks: []core.Level{{Px: 400.1, Sz: 1000}}}})
	}
	out := &noted{}
	a := New(out, Memory{})
	tr := engine.NewTrader("live", 1, engine.Steady, a, strategy.Grids{Spot: hl.Market{Coin: core.HXMR, SzDecimals: 5, Spot: true}, Perp: hl.Market{Coin: core.XMR, SzDecimals: 3}})
	tr.Handle(now, m, core.TickEvent{})
	tr.Handle(now, m, core.AccountEvent{Time: now, Quota: 10_000, Balance: core.Balance{USDC: 1000, HXMR: 1, Perp: -1, PerpEntry: 400}})
	tr.Decide(now, m, strategy.Limits{})
	var no []core.OrderAnswer
	for _, act := range out.acts {
		no = append(no, core.OrderAnswer{Cloid: act.Place.Cloid, Status: "rejected: trading is halted"})
	}
	if len(no) < 2 {
		t.Fatalf("%+v", out.acts)
	}
	tr.Handle(now, m, core.AnswerEvent{Orders: no})
	out.acts = nil
	tr.Decide(now+1, m, strategy.Limits{Exit: strategy.Orderly})
	if len(out.acts) != 1 || out.acts[0].Place == nil || out.acts[0].Place.Slot != "x" || out.acts[0].Place.Sz != 1 {
		t.Fatalf("%+v", out.acts)
	}
	if open := a.Open(); len(open) != len(no)+1 || !open[0].Refused || !open[0].Busy || open[len(no)].Refused {
		t.Fatalf("%+v", open)
	}
}

// silent is an exchange that takes everything and says nothing.
type silent struct{ since, paid int64 }

func (*silent) Act([]core.Action)        {}
func (s *silent) Sync(since, paid int64) { s.since, s.paid = since, paid }
func (*silent) Check()                   {}

// The exchange tells us again about the last fill that we know and about funding that
// we may know. Neither may count twice, and what is new must count.
func TestARestartBooksNothingTwice(t *testing.T) {
	g := strategy.Grids{Spot: hl.Market{Coin: core.HXMR, SzDecimals: 5, Spot: true}, Perp: hl.Market{Coin: core.XMR, SzDecimals: 3}}
	prices := func(now int64, px float64) *market.Market {
		m := market.New()
		for _, coin := range []string{core.XMR, core.HXMR} {
			m.Apply(now, core.BookEvent{Coin: coin, Book: core.Book{Time: now, Bids: []core.Level{{Px: px - .01, Sz: 1000}}, Asks: []core.Level{{Px: px + .01, Sz: 1000}}}})
		}
		return m
	}
	begin := func(now int64, m *market.Market, mem Memory) (*silent, *Account, *engine.Trader) {
		out := &silent{}
		a := New(out, mem)
		tr := engine.NewTrader("live", 1, engine.Steady, a, g)
		return out, a, tr
	}
	const hour = 3_600_000
	now := int64(1_800_000_000_000)
	m := prices(now, 400)
	_, a, tr := begin(now, m, Memory{Since: now - 1000, Paid: now - 1000})
	tr.Handle(now, m, core.TickEvent{})
	tr.Handle(now, m, core.AccountEvent{Time: now, Balance: core.Balance{USDC: 1000}})
	bought := core.Fill{Time: now + 5000, Coin: core.HXMR, Side: core.Buy, Px: 399, Sz: 1, Maker: true, ID: 7, Oid: 9, Cloid: engine.PaperMark}
	tr.Handle(now+5000, m, core.FillEvent{Fill: bought})
	tr.Handle(now+hour, m, core.FundingEvent{Time: now + hour, USD: 0.5})
	books, mem := tr.Save(), a.Memory()

	// A day later. While the bot was away the price fell by a tenth, a second order was
	// filled in the same millisecond as the first, and funding was paid once more.
	now += 24 * hour
	m = prices(now, 360)
	out, a, tr := begin(now, m, mem)
	tr.Load(books)
	tr.Handle(now, m, core.TickEvent{})
	if out.since != bought.Time || out.paid != bought.Time-5000+hour {
		t.Fatalf("asks for fills from %d and funding after %d", out.since, out.paid)
	}
	late := bought
	late.ID, late.Px, late.Sz = 8, 398, 0.5
	end := core.Balance{USDC: 1000 - 399 - 199 + 0.75, HXMR: 1.5}
	tr.Handle(now, m, core.AccountEvent{Time: now, Balance: end, Fills: []core.Fill{bought, late}, Funding: 0.25})
	profit, want := tr.Score.Profit(tr.Equity(m)), end.Equity(360, 360)-1000
	if math.Abs(profit-want) > 0.01 || math.Abs(tr.Ledger.Total()-want) > 0.01 || tr.Ledger.Fills != 2 || math.Abs(tr.Ledger.Funding-0.75) > 1e-9 {
		t.Fatalf("profit %.2f, want %.2f; %+v", profit, want, tr.Ledger)
	}

	// The books are rebuilt a second time in the same run: again nothing is new.
	a.resync()
	if out.paid != now {
		t.Fatalf("asks for funding after %d, but knows it up to %d", out.paid, now)
	}
	tr.Handle(now+1, m, core.AccountEvent{Time: now + 1, Balance: end})
	if tr.Ledger.Fills != 2 || math.Abs(tr.Score.Profit(tr.Equity(m))-want) > 0.01 {
		t.Fatalf("%+v", tr.Ledger)
	}

	// The exchange closes a position by force: that loss of 20 dollars is the bot's. The
	// same trade by the user's own hand is not.
	put := tr.Score.USD
	dear := core.Fill{Time: now + 2, Coin: core.XMR, Side: core.Buy, Px: 380, Sz: 1, ID: 20, Forced: true}
	if got := tr.Handle(now+2, m, core.FillEvent{Fill: dear}); len(got) != 1 || math.Abs(tr.Score.Profit(tr.Equity(m))-want+20) > 0.02 || tr.Score.USD != put {
		t.Fatalf("%+v %+v %+v", got, tr.Ledger, tr.Score)
	}
	dear.ID, dear.Forced = 21, false
	if got := tr.Handle(now+3, m, core.FillEvent{Fill: dear}); len(got) != 0 || math.Abs(tr.Score.Profit(tr.Equity(m))-want+20) > 0.02 || math.Abs(put-tr.Score.USD-20) > 0.02 {
		t.Fatalf("%+v %+v %+v", got, tr.Ledger, tr.Score)
	}
}

func TestLiveRemembersWhatWasPutIn(t *testing.T) {
	r := start(t, 8, eager(), func(_ *fakehl.Exchange, a *fakehl.Account) { a.USDC = 1300 })
	// 800 were put in before, the bot made 200 of it, and 300 came while it was away.
	r.main.Load(engine.Saved{Ledger: engine.Ledger{Capture: 200}, Score: engine.Score{USD: 800, Peak: 200}, Balance: core.Balance{USDC: 1000}})
	r.e.Holds = []engine.Hold{{From: engine.You, Limits: strategy.Limits{Pause: true}}}
	r.run(2*time.Second, nil)
	if s := r.main.Score; math.Abs(s.USD-1100) > 0.01 {
		t.Fatalf("%+v", s)
	}
	r.explained()
}

func TestLiveNoticesWhatOthersDo(t *testing.T) {
	p := eager()
	p.Edge = 50 // hardly any fills of our own
	r := start(t, 6, p, nil)
	r.run(2*time.Second, nil)
	r.x.See(user, func(a *fakehl.Account) { a.USDC += 500; a.HXMR += 1 }) // a deposit and a gift
	r.run(5*time.Second, nil)
	r.same("after a deposit")
	r.explained()
	if r.main.Score.USD < 1800 || math.Abs(r.main.Ledger.Capture) > 20 {
		t.Fatalf("a deposit is not profit: %+v %+v", r.main.Score, r.main.Ledger)
	}
	if b := r.acc.Balance(); math.Abs(b.Delta()) > 0.3 {
		t.Fatalf("the new HXMR was not hedged: %+v", b)
	}
}

// The drain pays USDC into the account while the bot trades. The profit does not jump:
// the money counts as put in.
func TestAPayoutOfTheDrainIsNotProfit(t *testing.T) {
	r := start(t, 11, eager(), func(x *fakehl.Exchange, _ *fakehl.Account) { x.SetStill(true) })
	r.run(3*time.Second, nil)
	profit := func() float64 { return r.main.Score.Profit(r.main.Equity(r.e.Market)) }
	before, put := profit(), r.main.Score.USD
	r.x.See(user, func(a *fakehl.Account) { a.USDC += 297.5 })
	r.run(5*time.Second, nil)
	r.same("after the payout")
	r.explained()
	if after, in := profit(), r.main.Score.USD-put; math.Abs(after-before) > 3 || math.Abs(in-297.5) > 3 {
		t.Fatalf("profit %.2f, then %.2f; %.2f was put in", before, after, in)
	}
}

func TestLiveATradeByHand(t *testing.T) {
	r := start(t, 9, eager(), func(x *fakehl.Exchange, a *fakehl.Account) {
		x.SetStill(true) // nobody takes the bot's own orders
		a.HXMR = 1
	})
	r.run(3*time.Second, nil)
	before, put := r.main.Score.Profit(r.main.Equity(r.e.Market)), r.main.Score.USD
	r.x.Hand(user, core.HXMR, core.Sell, 300, 0.8) // 40 dollars less than it is worth
	r.run(3*time.Second, nil)
	r.same("after a trade by hand")
	r.explained()
	if after := r.main.Score.Profit(r.main.Equity(r.e.Market)); math.Abs(after-before) > 3 || put-r.main.Score.USD < 35 {
		t.Fatalf("a trade by hand is not the bot's: profit %.2f, then %.2f; put in %.2f, then %.2f", before, after, put, r.main.Score.USD)
	}
	if r.main.Ledger.Fills != 0 || math.Abs(r.acc.Balance().Delta()) > 0.3 {
		t.Fatalf("%+v %+v", r.main.Ledger, r.acc.Balance())
	}
}

// Without its key the bot can do nothing, but it must see the account and say which
// orders rest there, and go on when the key works again.
func TestLiveKeyRevoked(t *testing.T) {
	r := start(t, 7, eager(), nil)
	r.run(2*time.Second, nil)
	r.x.SetStill(true)
	r.run(2*time.Second, nil)
	var key map[string]bool
	r.x.See(user, func(a *fakehl.Account) { key, a.Agents = a.Agents, nil })
	r.main.Params.Edge = 6 // so it wants to move its orders
	for end := time.Now().Add(10 * time.Second); r.acc.Trouble == "" && time.Now().Before(end); {
		r.run(100*time.Millisecond, nil)
	}
	if r.acc.Trouble == "" || r.acc.Ready() {
		t.Fatal("the bot did not notice that its key is dead")
	}
	n := r.acc.quota
	r.run(900*time.Millisecond, nil)
	if n-r.acc.quota > 12 {
		t.Fatalf("it keeps knocking: %d actions in a second", n-r.acc.quota)
	}
	r.run(3*time.Second, func() {
		if r.acc.Trouble == "" {
			t.Fatal("it forgot its trouble")
		}
	})
	rest := func() (out []fakehl.Order) {
		r.x.See(user, func(a *fakehl.Account) {
			for _, o := range a.Orders {
				out = append(out, *o)
			}
		})
		return out
	}
	r.same("without a key")
	open := r.acc.Open()
	if len(open) == 0 || len(open) != len(rest()) {
		t.Fatalf("we see %+v, the exchange has %+v", open, rest())
	}
	for i, o := range rest() {
		if open[i].Cloid != o.Cloid || open[i].Side != o.Side || open[i].Px != o.Px || open[i].Sz != o.Sz || open[i].Slot == "" {
			t.Fatalf("we see %+v, the exchange has %+v", open[i], o)
		}
	}
	// A new start with the dead key finds the same.
	again := New(r.wire, r.acc.Memory())
	r.main.Venue, r.acc = again, again
	r.run(2*time.Second, nil)
	if r.acc.Trouble == "" || !r.acc.Known() || len(r.acc.Open()) != len(open) {
		t.Fatalf("%q, known %v, %+v", r.acc.Trouble, r.acc.Known(), r.acc.Open())
	}
	r.same("after a start without a key")

	r.x.See(user, func(a *fakehl.Account) { a.Agents = key })
	r.run(4*time.Second, nil)
	if r.acc.Trouble != "" || !r.acc.Ready() || len(r.acc.Open()) == 0 || len(r.acc.Open()) != len(rest()) {
		t.Fatalf("%q, we see %+v, the exchange has %+v", r.acc.Trouble, r.acc.Open(), rest())
	}
	r.explained()
}

// A bot that rests or was stopped sends nothing. It must learn all the same that it
// could not sell any more.
func TestLiveAnIdleBotTriesItsKey(t *testing.T) {
	defer func(d time.Duration) { probeEvery = d }(probeEvery)
	probeEvery = 1500 * time.Millisecond
	r := start(t, 10, eager(), nil)
	r.e.Holds = []engine.Hold{{From: engine.You, Limits: strategy.Limits{Pause: true}}}
	r.run(3*time.Second, nil)
	if r.acc.Trouble != "" || !r.acc.Ready() {
		t.Fatal(r.acc.Trouble)
	}
	r.x.See(user, func(a *fakehl.Account) { a.Agents = nil })
	r.run(4*time.Second, nil)
	if r.acc.Trouble == "" {
		t.Fatal("an idle bot did not notice that its key is dead")
	}
}

// The bot died just after it had sent an order, which reaches the exchange when the next
// one has already looked there. That one must take it down all the same.
func TestARestartWaitsForAnOrderOnItsWay(t *testing.T) {
	actionLife, pause = 300*time.Millisecond, 100*time.Millisecond
	x := fakehl.New(11)
	defer x.Close()
	key, err := hl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	x.AddUser(user, key.Address(), 1000)
	mark := engine.LiveMark([]byte("test"))
	answers := make(chan feed.Raw, 10)
	wire := func(post func(feed.Raw)) *Wire {
		return NewWire(context.Background(), hl.NewClient(x.URL), key, user, strategy.Grids{Spot: x.Spot, Perp: x.Perp}, mark, post)
	}
	old, next := wire(func(feed.Raw) {}), wire(func(r feed.Raw) { answers <- r })
	next.Sync(time.Now().UnixMilli(), time.Now().UnixMilli())
	time.Sleep(200 * time.Millisecond) // what the order needs to get there
	old.Act([]core.Action{{Place: &core.Order{Slot: "b0", Coin: core.HXMR, Side: core.Buy, Px: 300, Sz: 0.2, Tif: core.PostOnly, Cloid: mark + "01623000" + "0000000000000001"}}})
	old.Wait()
	x.See(user, func(*fakehl.Account) {
		if n := x.Actions["order"]; n != 1 {
			t.Fatalf("the exchange took %d orders", n)
		}
	})
	if a := <-answers; a.Src != "own.account" {
		t.Fatalf("an answer about %s", a.Src)
	}
	x.See(user, func(a *fakehl.Account) {
		if len(a.Orders) != 0 {
			t.Fatalf("nobody knows of the order that came late: %+v", a.Orders[0])
		}
	})
}

// While the book of Monero has only one side there is no new price. What the exchange
// says about the account then must not get lost, or the bot waits for it for ever.
func TestTheAccountIsReadWithoutANewPrice(t *testing.T) {
	now := int64(1_800_000_000_000)
	acc := New(&silent{}, Memory{Since: now, Paid: now})
	e, main := engine.New(), engine.NewTrader("main", 1, eager(), acc, strategy.Grids{})
	e.Main, e.Traders = main, []*engine.Trader{main}
	book := func(asks ...core.Level) core.BookEvent {
		return core.BookEvent{Coin: core.XMR, Book: core.Book{Bids: []core.Level{{Px: 349.9, Sz: 1}}, Asks: asks}}
	}
	for i, ev := range []core.Event{
		book(core.Level{Px: 350.1, Sz: 1}), core.TickEvent{}, // it asks for the account
		book(),
		core.AccountEvent{Time: now, Balance: core.Balance{USDC: 100, HXMR: 1}},
	} {
		e.Apply(now+int64(i)*1000, []core.Event{ev})
	}
	if !acc.Sure() {
		t.Fatal("the bot still waits for an answer that has come")
	}
	if usd := main.Score.USD; math.Abs(usd-450) > 0.01 {
		t.Fatalf("an account with 100 dollars and one Monero at 350 counts as %.2f dollars", usd)
	}
}

// The exchange loses answers, refuses, breaks and hangs up. The books must be right
// again soon after, no order may be forgotten and the cap must hold.
func TestLiveInChaos(t *testing.T) {
	for _, seed := range []uint64{2, 3, 4} {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			if testing.Short() && seed > 2 {
				t.Skip()
			}
			r := start(t, seed, eager(), nil)
			r.run(2*time.Second, nil)
			r.x.SetChaos(fakehl.Chaos{Lose: 0.02, Refuse: 0.05, Break: 0.03, Delay: 120 * time.Millisecond, Cut: 0.004})
			r.run(15*time.Second, nil)
			r.x.SetChaos(fakehl.Chaos{})
			r.run(4*time.Second, nil)
			r.e.Holds = []engine.Hold{{From: engine.You, Limits: strategy.Limits{Pause: true}}}
			r.run(4*time.Second, nil)
			r.quiet()
			r.same("after chaos")
			r.explained()
			if r.x.MaxHXMR > mostHXMR+150 { // two changes can meet a fill in one moment
				t.Fatalf("held %.0f USD of HXMR, the cap is 400", r.x.MaxHXMR)
			}
			t.Logf("%d fills, %d hedges, %d resyncs, actions %v, most HXMR %.0f USD", r.main.Ledger.Fills, r.main.Ledger.Hedges, r.acc.Resyncs, r.x.Actions, r.x.MaxHXMR)
		})
	}
}

type reads struct {
	silent
	n, checks int
}

func (r *reads) Sync(int64, int64) { r.n++ }
func (r *reads) Check()            { r.checks++ }

// After a sleep the account is read again. A read that was under way shows what was
// there before the sleep, so another one follows it.
func TestAfterASleepTheAccountIsReadAgain(t *testing.T) {
	out := &reads{}
	a := New(out, Memory{})
	handle := func(ev core.Event) { a.Handle(1000, ev) }
	sleep := func() { handle(core.PowerEvent{Sleeping: true}); handle(core.PowerEvent{}) }
	handle(core.TickEvent{}) // the first read
	handle(core.AccountEvent{Time: 1})
	if out.n != 1 || !a.Sure() {
		t.Fatal(out.n)
	}
	sleep()
	if out.n != 2 || a.Sure() {
		t.Fatalf("%d reads", out.n)
	}
	sleep() // the second read has no answer yet
	handle(core.AccountEvent{Time: 2})
	if out.n != 3 || a.Sure() {
		t.Fatalf("%d reads; an old one must not do", out.n)
	}
	handle(core.AccountEvent{Time: 3})
	if out.n != 3 || !a.Sure() {
		t.Fatalf("%d reads", out.n)
	}

	// With the check goes the dead man's switch, which must not be set in a sleep.
	later := int64(1000)
	minute := func() { later += checkEvery + 1; a.Handle(later, core.TickEvent{}) }
	minute()
	handle(core.PowerEvent{Sleeping: true})
	minute()
	if out.checks != 1 {
		t.Fatalf("%d checks, one of them asleep", out.checks)
	}
	handle(core.PowerEvent{})
	handle(core.AccountEvent{Time: 4})
	minute()
	if out.checks != 2 {
		t.Fatalf("%d checks", out.checks)
	}
}

// moving changes the price at every fifth request, whatever the speed of the computer.
type moving struct {
	x    *fakehl.Exchange
	next http.RoundTripper
	mu   sync.Mutex
	n    int
}

func (m *moving) RoundTrip(r *http.Request) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.n++; m.n%5 == 0 {
		m.x.Step()
	}
	return m.next.RoundTrip(r)
}

// The cash and the hedge come in two answers. When the price moves between them, the cash
// looks different by what the hedge gained in that moment.
func TestTheAccountIsReadWhileThePriceMoves(t *testing.T) {
	defer func(a, p time.Duration) { actionLife, pause = a, p }(actionLife, pause)
	actionLife, pause = 0, 0
	x := fakehl.New(1)
	defer x.Close()
	key, err := hl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	a := x.AddUser(user, key.Address(), 1000)
	a.Perp, a.Entry, a.HXMR = -2, 350, 2
	client := hl.NewClient(x.URL)
	client.HTTP.Transport = &moving{x: x, next: client.HTTP.Transport}
	w := NewWire(context.Background(), client, key, user, strategy.Grids{Spot: x.Spot, Perp: x.Perp}, "0x01020304", func(feed.Raw) {})
	now, wrong := time.Now().UnixMilli(), 0
	for range 200 {
		e, err := w.sync(now, now)
		if err != nil {
			t.Fatal(err)
		}
		if e.Balance.HXMR != 2 || e.Balance.Perp != -2 {
			t.Fatalf("%+v", e.Balance)
		}
		if math.Abs(e.Balance.USDC-1000) > 0.001 {
			wrong++
		}
	}
	if wrong > 0 {
		t.Fatalf("the cash was wrong %d times of 200", wrong)
	}
}

// cash answers the spot balances with more or less dollars each time.
type cash struct {
	next http.RoundTripper
	usdc func(look int) float64
	mu   sync.Mutex
	n    int
}

func (c *cash) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if !bytes.Contains(body, []byte("spotClearinghouseState")) {
		return c.next.RoundTrip(r)
	}
	c.mu.Lock()
	c.n++
	usdc := c.usdc(c.n)
	c.mu.Unlock()
	answer := fmt.Sprintf(`{"balances":[{"token":0,"total":"%.6f"}]}`, usdc)
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
}

// Looks that never agree give no account: the last one could be wrong by any amount.
// A difference that the minute check lets pass is no reason to have no account.
func TestAnAccountThatNeverLooksTheSame(t *testing.T) {
	defer func(a, p time.Duration) { actionLife, pause = a, p }(actionLife, pause)
	actionLife, pause = 0, 0
	x := fakehl.New(1)
	defer x.Close()
	key, err := hl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	x.AddUser(user, key.Address(), 1000)
	for _, c := range []struct {
		step float64
		ok   bool
	}{{2, false}, {0.01, true}} {
		client := hl.NewClient(x.URL)
		client.HTTP.Transport = &cash{next: http.DefaultTransport, usdc: func(n int) float64 { return 1000 + c.step*float64(n) }}
		w := NewWire(context.Background(), client, key, user, strategy.Grids{Spot: x.Spot, Perp: x.Perp}, "0x01020304", func(feed.Raw) {})
		now := time.Now().UnixMilli()
		e, err := w.sync(now, now)
		if (err == nil) != c.ok {
			t.Errorf("looks that differ by %v: %+v, %v", c.step, e.Balance, err)
		}
	}
}

// A request that is under way, or one that never got a clear answer, may still arrive.
func TestSettled(t *testing.T) {
	defer func(a, p time.Duration) { actionLife, pause = a, p }(actionLife, pause)
	actionLife, pause = 100*time.Millisecond, 0
	x := fakehl.New(1)
	defer x.Close()
	key, err := hl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	x.AddUser(user, key.Address(), 1000)
	w := NewWire(context.Background(), hl.NewClient(x.URL), key, user, strategy.Grids{Spot: x.Spot, Perp: x.Perp}, "0x01020304", func(feed.Raw) {})
	place := func(n int) []core.Action {
		return []core.Action{{Place: &core.Order{Coin: core.HXMR, Side: core.Buy, Px: 300, Sz: 0.2, Tif: core.PostOnly, Cloid: fmt.Sprintf("0x0102030401623000%016x", n)}}}
	}
	if w.Settled() {
		t.Fatal("a bot that ran before may have sent something a moment ago")
	}
	time.Sleep(150 * time.Millisecond)
	w.Act(place(1))
	w.Wait()
	if !w.Settled() {
		t.Fatal("the answer is there")
	}
	x.SetChaos(fakehl.Chaos{Lose: 1})
	w.Act(place(2))
	w.Wait()
	if w.Settled() {
		t.Fatal("the answer got lost")
	}
	time.Sleep(150 * time.Millisecond)
	if !w.Settled() {
		t.Fatal("it is too old to arrive")
	}
	x.SetChaos(fakehl.Chaos{Refuse: 1})
	w.Act(place(3))
	w.Wait()
	if !w.Settled() {
		t.Fatal("nothing of it was done")
	}
}
