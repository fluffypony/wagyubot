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

// Beyond its quota an account gets one action every ten seconds, and cancels.
func TestQuota(t *testing.T) {
	a := setup()
	a.used = 10_000
	a.Submit(100_000, []core.Action{place("one", core.Buy, 99, 1), place("two", core.Buy, 98, 1)})
	a.Submit(109_000, []core.Action{place("three", core.Buy, 97, 1)})
	a.Submit(110_000, []core.Action{place("four", core.Buy, 96, 1)})
	a.Handle(112_000, core.TickEvent{})
	var got string
	for _, o := range a.Open() {
		got += o.Cloid + " "
	}
	if got != "one four " {
		t.Fatal(got)
	}
	a.Submit(113_000, []core.Action{{Cancel: "one"}, {Cancel: "four"}})
	a.Handle(115_000, core.TickEvent{})
	if n := len(a.Open()); n != 0 {
		t.Fatalf("%d orders left", n)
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

// The numbers are from a recording: a book update came before the trade it already
// contained. The 1.77302 in front of us were cut to 0.73142 by a trade of 1.0416,
// so nothing is left for us.
func TestBookBeforeItsTradeCountsOnce(t *testing.T) {
	a := New(10_000, core.BaseFees, lat)
	a.Bal.HXMR = 10
	a.Handle(1400, book(1000, 354, 5, 354.81, 1.77302))
	a.Submit(2000, []core.Action{place("a", core.Sell, 354.81, 0.4)})
	a.Handle(3000, core.TickEvent{})
	a.Handle(3900, book(3500, 354, 5, 354.81, 0.73142))
	if _, sz := fills(a.Handle(3901, trade(3500, core.Buy, 354.81, 1.0416))); sz != 0 {
		t.Fatalf("filled %v from size that was already gone", sz)
	}
	// The rest of the queue and then ours, by one trade that comes before its book.
	if _, sz := fills(a.Handle(4900, trade(4500, core.Buy, 354.81, 0.83142))); math.Abs(sz-0.1) > 1e-9 {
		t.Fatalf("filled %v, want 0.1", sz)
	}
	// A trade much later than a cancelled queue is new volume.
	b := New(10_000, core.BaseFees, lat)
	b.Bal.HXMR = 10
	b.Handle(1400, book(1000, 354, 5, 354.81, 2))
	b.Submit(2000, []core.Action{place("a", core.Sell, 354.81, 0.4)})
	b.Handle(3000, core.TickEvent{})
	b.Handle(3900, book(3500, 354, 5, 354.81, 1))
	if _, sz := fills(b.Handle(4500, trade(4100, core.Buy, 354.81, 1.3))); math.Abs(sz-0.3) > 1e-9 {
		t.Fatalf("filled %v, want 0.3", sz)
	}
}

func TestCrossedOrderIsFilled(t *testing.T) {
	a := setup()
	a.Submit(2000, []core.Action{place("b", core.Buy, 100, 2)})
	a.Handle(3000, core.TickEvent{})
	// Somebody offers at 99.5: on the exchange they would have sold to us at 100.
	_, sz := fills(a.Handle(3500, book(3000, 99, 5, 99.5, 1.2)))
	if math.Abs(sz-1.2) > 1e-9 {
		t.Fatalf("filled %v, want 1.2", sz)
	}
	if o := a.Open(); len(o) != 1 || math.Abs(o[0].Sz-0.8) > 1e-9 {
		t.Fatalf("%+v", o)
	}
	// A book from before our order arrived says nothing about it.
	b := setup()
	b.Submit(2000, []core.Action{place("b", core.Buy, 100, 2)})
	if n, _ := fills(b.Handle(2500, book(2100, 99, 5, 99.5, 1.2))); n != 0 {
		t.Fatal("filled before it arrived")
	}
}

// One offer cannot fill two of our orders, nor the same order twice because the book
// still shows it.
func TestACrossingOfferCountsOnce(t *testing.T) {
	a := setup()
	a.Submit(2000, []core.Action{place("near", core.Buy, 100, 1), place("far", core.Buy, 99.9, 1)})
	a.Handle(2900, core.TickEvent{})
	at := int64(3000)
	offer := func(sz float64) (got float64) {
		at += 500
		b := core.Book{Time: at, Bids: []core.Level{{Px: 98, Sz: 5}}, Asks: []core.Level{{Px: 99, Sz: sz}, {Px: 103, Sz: 9}}}
		if sz == 0 {
			b.Asks = b.Asks[1:]
		}
		_, got = fills(a.Handle(at+500, core.BookEvent{Coin: core.HXMR, Book: b}))
		return got
	}
	for i, x := range []struct{ shown, want float64 }{
		{0.3, 0.3}, {0.3, 0}, {0.5, 0.2}, {0.4, 0}, {0.6, 0.2}, {0, 0}, {0.3, 0.3}, {0.9, 0.6}, {1.5, 0.4},
	} {
		if got := offer(x.shown); math.Abs(got-x.want) > 1e-9 {
			t.Fatalf("step %d, %.1f shown: bought %.2f, want %.2f", i, x.shown, got, x.want)
		}
	}
	if n := len(a.Open()); n != 0 {
		t.Fatalf("%d orders left after both were filled", n)
	}
}

// On a tape nobody knows who stood before us, so the lab can say how much to assume.
func TestOthersFirstOnATape(t *testing.T) {
	a := setup()
	a.Drawn, a.Ahead = true, 300
	a.Submit(2000, []core.Action{place("b", core.Buy, 100, 2)})
	a.Handle(3000, core.TickEvent{})
	a.Handle(3400, book(3000, 99, 5, 101, 7)) // shows nothing at our price
	for i, x := range []struct{ px, sz, want float64 }{{100, 2, 0}, {99, 1.5, 0.5}, {100, 1, 1}, {99, 1, 0.5}} {
		if _, sz := fills(a.Handle(4000+int64(i), trade(3500+int64(i), core.Sell, x.px, x.sz))); math.Abs(sz-x.want) > 1e-9 {
			t.Fatalf("trade %d: filled %v, want %v", i, sz, x.want)
		}
	}
}

func TestPerpNeedsMargin(t *testing.T) {
	a := New(100, core.BaseFees, lat)
	a.Handle(1400, core.BookEvent{Coin: core.XMR, Book: core.Book{Time: 1000, Bids: []core.Level{{Px: 100, Sz: 50}}, Asks: []core.Level{{Px: 101, Sz: 50}}}})
	short := func(id string, sz float64, reduce bool) []core.Event {
		a.Submit(2000, []core.Action{{Place: &core.Order{Cloid: id, Slot: "h", Coin: core.XMR, Side: core.Sell, Px: 99, Sz: sz, Tif: core.Taker, ReduceOnly: reduce}}})
		return a.Handle(3000, core.TickEvent{})
	}
	if s := status(short("1", 6, false), "1"); !strings.Contains(s, "margin") {
		t.Fatalf("600 USD on 100 USD of margin: %q", s)
	}
	if s := status(short("2", 1, true), "2"); !strings.Contains(s, "match") {
		t.Fatalf("reduce-only opened a position: %q", s)
	}
	if _, sz := fills(short("3", 4, false)); sz != 4 {
		t.Fatalf("filled %v, want 4", sz)
	}
}
