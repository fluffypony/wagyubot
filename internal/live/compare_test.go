package live

import (
	"math"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/paper"
)

// compared is a live account with the paper copy of its orders beside it, and the
// events that the exchange would send it, at times that the test chooses.
type compared struct {
	engine.Compared
	t    *testing.T
	now  int64
	oid  int64
	fill int64
}

func newCompared(t *testing.T, hxmr float64) *compared {
	c := &compared{t: t, now: 100_000, Compared: engine.Compared{Venue: New(&silent{}, Memory{}), Shadow: paper.NewShadow(paper.Tally{})}}
	c.Shadow.Delays(100, 100)
	c.at(core.TickEvent{})
	c.at(core.AccountEvent{Time: c.now, Balance: core.Balance{USDC: 1000, HXMR: hxmr}})
	c.book(0)
	return c
}

// at shows one event, one second after the one before.
func (c *compared) at(ev core.Event) {
	c.now += 1000
	c.Handle(c.now, ev)
}

// book shows a market of 99 to 101, with others' size at 100 and at 100.5.
func (c *compared) book(others float64) {
	b := core.Book{Time: c.now + 1000, Bids: []core.Level{{Px: 99, Sz: 5}}, Asks: []core.Level{{Px: 101, Sz: 5}}}
	if others > 0 {
		b.Bids = []core.Level{{Px: 100, Sz: others}, {Px: 99, Sz: 5}}
	}
	c.at(core.BookEvent{Coin: core.HXMR, Book: b})
}

func (c *compared) order(id string, side core.Side, px, sz float64) *core.Order {
	return &core.Order{Cloid: id, Slot: "s", Coin: core.HXMR, Side: side, Px: px, Sz: sz, Tif: core.PostOnly}
}

func (c *compared) do(a core.Action) {
	c.now += 1000
	c.Submit(c.now, []core.Action{a})
}

// answer says what the exchange made of the last action.
func (c *compared) answer(id, status string) {
	c.oid++
	c.at(core.AnswerEvent{Orders: []core.OrderAnswer{{Cloid: id, Oid: c.oid, Status: status}}})
}

// trade is a public trade of somebody who sells.
func (c *compared) trade(px, sz float64) int64 {
	c.at(core.TradeEvent{Coin: core.HXMR, Time: c.now + 1000, Side: core.Sell, Px: px, Sz: sz})
	return c.now
}

// filled is the exchange's word that it filled the real order, at the time of a trade.
func (c *compared) filled(id string, when int64, px, sz float64) {
	c.fill++
	c.at(core.FillEvent{Fill: core.Fill{Time: when, Coin: core.HXMR, Side: core.Buy, Px: px, Sz: sz, Maker: true, Cloid: id, Oid: c.oid, ID: c.fill}})
}

func (c *compared) counted(what string, real, sim, orders float64) {
	c.t.Helper()
	got := c.Shadow.Tally
	// The test lasts seconds, so almost nothing fades.
	if math.Abs(got.Real-real) > 0.05 || math.Abs(got.Sim-sim) > 0.05 || math.Abs(got.Orders-orders) > 0.001 {
		c.t.Fatalf("%s: counted %.2f real, %.2f simulated, %.3f orders, want %v, %v, %v", what, got.Real, got.Sim, got.Orders, real, sim, orders)
	}
}

func TestWhatTheComparisonCounts(t *testing.T) {
	c := newCompared(t, 0)

	// The real order gets 0.25 of a trade that the copy takes 1 of, then the rest of
	// its own, which the copy has had already.
	c.do(core.Action{Place: c.order("a", core.Buy, 100, 1)})
	c.answer("a", "open")
	at := c.trade(100, 2)
	c.filled("a", at, 100, 0.25)
	c.counted("a part", 25, 100, 1)

	// Others stand at the price, which the copy sees and the real order is ahead of.
	c.book(0.5)
	c.do(core.Action{Place: c.order("b", core.Buy, 100, 1)})
	c.answer("b", "open")
	// The exchange's word about the fill comes before the public trade.
	c.filled("b", c.now+500, 100, 1)
	c.at(core.TradeEvent{Coin: core.HXMR, Time: c.now - 500, Side: core.Sell, Px: 100, Sz: 1})
	c.counted("an earlier trade", 125, 150, 2)
	c.trade(100, 1) // nothing is left of the real order, so nothing is left for the copy
	c.counted("a later trade", 125, 150, 2)

	// A refused order is no trial, whatever the copy would have filled meanwhile. The
	// copy is never short of balance, so it sells what the account may not.
	c.book(0)
	c.do(core.Action{Place: c.order("c", core.Sell, 100, 1)})
	c.at(core.TradeEvent{Coin: core.HXMR, Time: c.now + 1000, Side: core.Buy, Px: 100, Sz: 1})
	c.counted("before the answer", 125, 150, 2)
	c.answer("c", "rejected: insufficient balance")
	c.counted("refused", 125, 150, 2)
	c.trade(100, 1)
	c.counted("after a refusal", 125, 150, 2)

	// A trade before the answer counts once the order turns out to rest.
	c.do(core.Action{Place: c.order("d", core.Buy, 100, 1)})
	c.trade(100, 0.5)
	c.answer("d", "open")
	c.counted("before the answer", 125, 200, 3)

	// A moved order is a new trial, also when the copy of the old one is filled and gone.
	c.trade(100, 1)
	c.counted("the rest", 125, 250, 3)
	c.do(core.Action{Modify: c.order("d", core.Buy, 100.5, 1)})
	c.answer("d", "open")
	at = c.trade(100.5, 1)
	c.filled("d", at, 100.5, 1)
	c.counted("moved", 225.5, 350.5, 4)

	// It was filled at the old price while the change was on its way. What it would have
	// become takes nothing after that.
	c.book(5) // so that the copy waits behind others
	c.do(core.Action{Place: c.order("x", core.Buy, 100, 1)})
	c.answer("x", "open")
	c.do(core.Action{Modify: c.order("x", core.Buy, 100.5, 1)})
	c.filled("x", c.now+50, 100, 1)
	c.trade(100.5, 1)
	c.counted("filled before it moved", 325.5, 350.5, 5)
	c.book(0)

	// A cancelled order takes nothing any more.
	c.do(core.Action{Place: c.order("e", core.Buy, 100, 1)})
	c.answer("e", "open")
	c.do(core.Action{Cancel: "e"})
	c.answer("e", "done")
	c.trade(100, 1)
	c.counted("cancelled", 325.5, 350.5, 5)

	// When the account has to be read again, nobody knows what became of the orders.
	c.do(core.Action{Place: c.order("f", core.Buy, 100, 1)})
	c.answer("f", "open")
	c.at(core.LinkEvent{Feed: "hyperliquid", Up: true})
	// The account that is read afterwards has a fill of it, whose trade the copy missed.
	c.at(core.AccountEvent{Time: c.now, Balance: core.Balance{USDC: 1000}, Fills: []core.Fill{
		{Time: c.now, Coin: core.HXMR, Side: core.Buy, Px: 100, Sz: 1, Maker: true, Cloid: "f", ID: 99}}})
	c.trade(100, 1)
	c.counted("unknown", 325.5, 350.5, 5)

	// A sale counts like a purchase.
	c.do(core.Action{Place: c.order("g", core.Sell, 100, 1)})
	c.answer("g", "open")
	c.at(core.TradeEvent{Coin: core.HXMR, Time: c.now + 1000, Side: core.Buy, Px: 100, Sz: 1})
	c.counted("sold", 325.5, 450.5, 6)
}

// Both the order and its copy may fill while a change is on its way. That is still the
// order as it was: one order, not two.
func TestAFillDuringAChangeIsOfTheOrderBeforeIt(t *testing.T) {
	// The exchange refuses the change, because the order was filled before it arrived.
	c := newCompared(t, 0)
	c.do(core.Action{Place: c.order("a", core.Buy, 100, 1)})
	c.answer("a", "open")
	c.filled("a", c.trade(100, 0.25), 100, 0.25)
	c.do(core.Action{Modify: c.order("a", core.Buy, 100.5, 1)})
	at := c.now + 50
	c.filled("a", at, 100, 0.75)
	c.answer("a", "gone")
	c.counted("refused", 100, 25, 1)
	// The public trade that took it comes after the exchange's word.
	c.at(core.TradeEvent{Coin: core.HXMR, Time: at, Side: core.Sell, Px: 100, Sz: 0.75})
	c.counted("its trade", 100, 100, 1)

	// A change that travels for five seconds and is accepted.
	c = newCompared(t, 0)
	c.Shadow.Delays(5000, 100)
	c.do(core.Action{Place: c.order("a", core.Buy, 100, 1)})
	for range 6 {
		c.book(0)
	}
	c.answer("a", "open")
	c.filled("a", c.trade(100, 0.25), 100, 0.25)
	c.do(core.Action{Modify: c.order("a", core.Buy, 99.5, 1)})
	c.filled("a", c.trade(100, 0.25), 100, 0.25)
	c.answer("a", "open")
	c.counted("on its way", 50, 50, 1)
	// What it fills after that is of the new version.
	for range 6 {
		c.book(0)
	}
	c.filled("a", c.trade(99.5, 0.25), 99.5, 0.25)
	c.counted("changed", 74.875, 74.875, 2)
}

// An account with other people in front of it, which only the truth knows about, gets
// that share of the fills. The copy is never refused for lack of balance or quota.
func TestTheComparisonFindsAQueue(t *testing.T) {
	real := paper.New(10_000, core.BaseFees, 100)
	real.Drawn, real.Ahead = true, 50 // half a coin, at 100
	real.Bal.HXMR = 100
	c := engine.Compared{Venue: real, Shadow: paper.NewShadow(paper.Tally{})}
	c.Shadow.Delays(100, 100)
	now := int64(100_000)
	at := func(ev core.Event) {
		now += 1000
		c.Handle(now, ev)
	}
	for range 20_000 { // far more actions than the exchange gives
		c.Shadow.Submit(now, []core.Action{{Cancel: "none"}})
	}
	at(core.BookEvent{Coin: core.HXMR, Book: core.Book{Time: now, Bids: []core.Level{{Px: 99, Sz: 5}}, Asks: []core.Level{{Px: 101, Sz: 5}}}})
	for i := range 40 {
		id := string(rune('A' + i))
		c.Submit(now, []core.Action{{Place: &core.Order{Cloid: id, Slot: "s", Coin: core.HXMR, Side: core.Sell, Px: 100, Sz: 1, Tif: core.PostOnly}}})
		at(core.TickEvent{})
		if _, _, ok := c.Shadow.Tally.Share(now); ok != (i >= enough) {
			t.Fatalf("after %d orders: %v, %+v", i, ok, c.Shadow.Tally)
		}
		at(core.TradeEvent{Coin: core.HXMR, Time: now + 1000, Side: core.Buy, Px: 100, Sz: 1})
		c.Submit(now, []core.Action{{Cancel: id}})
		at(core.TickEvent{})
	}
	share, orders, ok := c.Shadow.Tally.Share(now)
	if !ok || orders != 40 || math.Abs(share-0.5) > 1e-6 {
		t.Fatalf("share %v of %d orders, %v: %+v", share, orders, ok, c.Shadow.Tally)
	}
	// Three quiet weeks later that is too old to tell.
	if _, orders, ok = c.Shadow.Tally.Share(now + 21*86_400_000); ok || orders != 5 {
		t.Fatalf("%d orders, %v", orders, ok)
	}
}

const enough = 20
