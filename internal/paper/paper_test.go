package paper

import (
	"math"
	"strings"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
)

const lat = 400

func setup() *Account {
	a := New(10_000, core.BaseFees, lat)
	a.Bal.HXMR = 10
	a.Handle(1000+lat, book(1000, 100, 5, 101, 7))
	return a
}

func book(t int64, bid, bidSz, ask, askSz float64) core.Event {
	return core.BookEvent{Coin: core.HXMR, Book: core.Book{Time: t, Bids: []core.Level{{Px: bid, Sz: bidSz}, {Px: bid - 1, Sz: 50}}, Asks: []core.Level{{Px: ask, Sz: askSz}, {Px: ask + 1, Sz: 50}}}}
}

func trade(t int64, side core.Side, px, sz float64) core.Event {
	return core.TradeEvent{Coin: core.HXMR, Time: t, Side: side, Px: px, Sz: sz}
}

func place(slot string, side core.Side, px, sz float64) core.Action {
	return core.Action{Place: &core.Order{Cloid: slot, Slot: slot, Coin: core.HXMR, Side: side, Px: px, Sz: sz, Tif: core.PostOnly}}
}

func fills(evs []core.Event) (n int, sz float64) {
	for _, e := range evs {
		if f, ok := e.(core.FillEvent); ok {
			n++
			sz += f.Fill.Sz
		}
	}
	return
}

func status(evs []core.Event, cloid string) string {
	s := ""
	for _, e := range evs {
		if o, ok := e.(core.OrderEvent); ok && o.Cloid == cloid {
			s = o.Status
		}
	}
	return s
}

func TestQueueIsServedBeforeUs(t *testing.T) {
	a := setup()
	a.Submit(2000, []core.Action{place("b", core.Buy, 100, 2)})
	a.Handle(3000, core.TickEvent{})
	if _, sz := fills(a.Handle(3500, trade(3000, core.Sell, 100, 4))); sz != 0 {
		t.Fatalf("filled %v while 5 were ahead", sz)
	}
	if _, sz := fills(a.Handle(3600, trade(3100, core.Sell, 100, 1.5))); math.Abs(sz-0.5) > 1e-9 {
		t.Fatalf("filled %v, want 0.5", sz)
	}
	if _, sz := fills(a.Handle(3700, trade(3200, core.Sell, 99, 9))); math.Abs(sz-1.5) > 1e-9 {
		t.Fatalf("a trade through our price must fill the rest, got %v", sz)
	}
	if len(a.Open()) != 0 {
		t.Fatal("order still open")
	}
	if want := 12 - 2*0.0004; math.Abs(a.Bal.HXMR-want) > 1e-9 {
		t.Fatalf("HXMR %v, want %v (the fee is paid in HXMR)", a.Bal.HXMR, want)
	}
}

func TestNoFillBeforeTheOrderArrives(t *testing.T) {
	a := setup()
	a.Submit(2000, []core.Action{place("b", core.Buy, 100.5, 2)}) // alone at the best price
	if n, _ := fills(a.Handle(2300, trade(2399, core.Sell, 100, 5))); n != 0 {
		t.Fatal("filled by a trade from before our order reached the exchange")
	}
	if _, sz := fills(a.Handle(2900, trade(2400, core.Sell, 100, 1))); sz != 1 {
		t.Fatalf("a better price is filled first, got %v", sz)
	}
}

func TestCancelRace(t *testing.T) {
	a := setup()
	a.Submit(2000, []core.Action{place("b", core.Buy, 100.5, 5)})
	a.Handle(2900, core.TickEvent{})
	a.Submit(3000, []core.Action{{Cancel: "b"}})
	if _, sz := fills(a.Handle(3700, trade(3399, core.Sell, 100, 1))); sz != 1 {
		t.Fatal("a trade before the cancel arrives still fills us")
	}
	ev := a.Handle(3900, trade(3401, core.Sell, 100, 1))
	if n, _ := fills(ev); n != 0 || status(ev, "b") != "canceled" {
		t.Fatalf("filled after the cancel: %v", ev)
	}
}

func TestModifyOfAFilledOrderPlacesNothing(t *testing.T) {
	a := setup()
	a.Submit(2000, []core.Action{place("b", core.Buy, 100.5, 1)})
	a.Handle(2900, core.TickEvent{})
	m := core.Order{Cloid: "b", Slot: "b", Coin: core.HXMR, Side: core.Buy, Px: 100.2, Sz: 1, Tif: core.PostOnly}
	a.Submit(3000, []core.Action{{Modify: &m}})
	a.Handle(3700, trade(3300, core.Sell, 100, 5))
	a.Handle(4500, core.TickEvent{})
	if n := len(a.Open()); n != 0 {
		t.Fatalf("%d orders open after a fill that crossed the modify", n)
	}
	// And a normal modify moves the order.
	a.Submit(5000, []core.Action{place("b2", core.Buy, 100.5, 1)})
	a.Handle(5900, core.TickEvent{})
	m.Cloid = "b2"
	a.Submit(6000, []core.Action{{Modify: &m}})
	a.Handle(6900, core.TickEvent{})
	if o := a.Open(); len(o) != 1 || o[0].Px != 100.2 {
		t.Fatalf("%+v", o)
	}
}

func TestRejects(t *testing.T) {
	a := setup()
	a.Submit(2000, []core.Action{place("cross", core.Buy, 101, 1), place("small", core.Buy, 99, 0.05), place("poor", core.Sell, 105, 11), place("ok", core.Sell, 105, 6), place("held", core.Sell, 106, 6)})
	ev := a.Handle(3000, core.TickEvent{})
	for id, want := range map[string]string{"cross": "rejected: post-only", "small": "rejected: below", "poor": "rejected: not enough", "ok": "open", "held": "rejected: not enough"} {
		if got := status(ev, id); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}

func TestTakerAndFunding(t *testing.T) {
	a := New(10_000, core.BaseFees, lat)
	const hour = 3_600_000
	a.Handle(hour, core.CtxEvent{Coin: core.XMR, Funding: 0.0001, Oracle: 100})
	a.Handle(hour, core.TickEvent{})
	a.Handle(hour+500, core.BookEvent{Coin: core.XMR, Book: core.Book{Time: hour + 100, Bids: []core.Level{{Px: 100, Sz: 1}, {Px: 99, Sz: 5}}, Asks: []core.Level{{Px: 101, Sz: 9}}}})
	a.Submit(hour+600, []core.Action{{Place: &core.Order{Cloid: "h", Coin: core.XMR, Side: core.Sell, Px: 98, Sz: 3, Tif: core.Taker}}})
	if n, _ := fills(a.Handle(hour+900, core.TickEvent{})); n != 0 {
		t.Fatal("an IOC order needs time to arrive")
	}
	ev := a.Handle(hour+1500, core.TickEvent{})
	n, sz := fills(ev)
	if n != 1 || sz != 3 {
		t.Fatalf("%v", ev)
	}
	avg := (100 + 99*2) / 3.0
	if math.Abs(a.Bal.PerpEntry-avg) > 1e-9 || math.Abs(a.Bal.USDC-(10_000-3*avg*0.00045)) > 1e-9 {
		t.Fatalf("%+v", a.Bal)
	}
	before := a.Bal.USDC
	a.Handle(2*hour+1, core.TickEvent{})
	if got := a.Bal.USDC - before; math.Abs(got-3*100*0.0001) > 1e-9 || math.Abs(a.Funding-got) > 1e-9 {
		t.Fatalf("a short earns positive funding, got %v", got)
	}
}

// One trade cannot fill more than its own size, however many orders we have.
func TestTradeSizeIsShared(t *testing.T) {
	a := setup()
	a.Submit(2000, []core.Action{place("b1", core.Buy, 100.5, 1), place("b2", core.Buy, 100.2, 3)})
	a.Handle(3000, core.TickEvent{})
	n, sz := fills(a.Handle(3500, trade(3000, core.Sell, 100, 2)))
	if n != 2 || math.Abs(sz-2) > 1e-9 {
		t.Fatalf("%d fills, %v", n, sz)
	}
}
