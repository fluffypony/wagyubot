// Package paper is a simulated exchange account that trades against live or
// recorded market data. It is built to be hard on the strategy:
//
//   - an order becomes active only after it had time to travel to the exchange,
//     and we learn of a fill only when the public trade reaches us;
//   - an order joins the back of the queue at its price, and size that is cancelled
//     is assumed to come from behind us;
//   - we are filled only by volume that really traded at or beyond our price, or when
//     somebody offers a better price than ours: on the exchange that order would have
//     met ours first, and it is never good news;
//   - a post-only order that would cross is rejected, as on the exchange.
//
// One thing it cannot know is how other traders would have reacted to our order.
package paper

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/fluffypony/wagyubot/internal/core"
)

type order struct {
	core.Order
	from  int64   // active for trades at or after this exchange time
	until int64   // not active for trades at or after this exchange time, 0 = open end
	last  int64   // no trade after this exchange time fills it, though it stays; 0 = none
	ahead float64 // size in front of us, valid once queued
	went  []gone  // size that a book already showed as gone, most recent last
	ready bool    // checked against the book and queued
	next  *order  // the order that replaces this one when it is gone
}

// gone is size in front of us that disappeared from the book of an exchange time.
// The trade that took it may reach us only afterwards, and must not count twice.
type gone struct {
	at int64
	sz float64
}

// late is how long after a book we still expect the trades that explain it, ms.
const late = 3_000

// Account is a simulated account. It is not safe for concurrent use.
type Account struct {
	Bal     core.Balance
	Fees    core.Fees
	Latency int64 // ms from our decision to the exchange's book
	// Seen is the delay from an exchange event to our knowledge of it, measured
	// from the feed; IOC orders execute on the book as it is after this delay.
	Seen int64
	// Drawn says that the book is not a real one, so that nothing follows from what it
	// shows at our price or beyond. Ahead is then how many USD of other people's orders
	// stand before each new order of ours. Only the lab's tapes need this.
	Drawn bool
	Ahead float64

	books   map[string]*core.Book
	taken   map[string]map[float64]float64 // by coin and price: what crossed took of a level
	orders  []*order
	funding float64 // current hourly rate of the XMR perp
	oracle  float64
	hour    int64
	fillID  int64
	used    int64   // actions sent
	extraAt int64   // the last action beyond the quota
	volume  float64 // USD traded
	// Funding collects the funding received since the start, in USD.
	Funding float64
}

// New returns an account with some USDC.
func New(usdc float64, fees core.Fees, latency int64) *Account {
	return &Account{Bal: core.Balance{USDC: usdc}, Fees: fees, Latency: latency, Seen: latency,
		books: map[string]*core.Book{}, taken: map[string]map[float64]float64{}}
}

// Saved is what must survive a restart. Open orders do not.
type Saved struct {
	Balance core.Balance `json:"balance"`
	Funding float64      `json:"funding"`
	Used    int64        `json:"used"`
	Volume  float64      `json:"volume"`
}

// Save returns the state of the account.
func (a *Account) Save() Saved { return Saved{a.Bal, a.Funding, a.used, a.volume} }

// Load brings back a saved account.
func (a *Account) Load(s Saved) {
	a.Bal, a.Funding, a.used, a.volume = s.Balance, s.Funding, s.Used, s.Volume
}

// Deposit puts HXMR into the account, as if somebody had sent it.
func (a *Account) Deposit(hxmr float64) { a.Bal.HXMR += hxmr }

// Scale makes everything the account holds larger or smaller. The perp comes in whole
// lots, and lots cuts a size to them. Orders of the old size could be too large for what
// is there now, so they go.
func (a *Account) Scale(r float64, lots func(float64) float64) {
	a.Bal.USDC *= r
	a.Bal.HXMR *= r
	a.Bal.Perp = math.Copysign(lots(math.Abs(a.Bal.Perp)*r), a.Bal.Perp)
	a.orders = nil
}

// Submit takes orders at a local time. Results come back from Handle.
func (a *Account) Submit(now int64, acts []core.Action) {
	at := now + a.Latency
	for _, act := range acts {
		a.used++
		if act.Cancel == "" && a.Quota() < 0 { // the exchange takes one of these every 10 s
			if now-a.extraAt < 10_000 {
				continue
			}
			a.extraAt = now
		}
		switch {
		case act.Place != nil:
			a.orders = append(a.orders, &order{Order: *act.Place, from: at})
		case act.Modify != nil:
			if o := a.find(act.Modify.Cloid); o != nil {
				o.until = at
				o.next = &order{Order: *act.Modify, from: at}
			}
		case act.Cancel != "":
			if o := a.find(act.Cancel); o != nil {
				o.until, o.next = at, nil
			}
		}
	}
}

func (a *Account) find(cloid string) *order {
	for _, o := range a.orders {
		if o.Cloid == cloid {
			return o
		}
	}
	return nil
}

// Handle advances the account with one market event and returns what happened to it.
func (a *Account) Handle(now int64, ev core.Event) []core.Event {
	var out []core.Event
	switch e := ev.(type) {
	case core.BookEvent:
		b := e.Book
		a.books[e.Coin] = &b
		out = a.settle(b.Time, now, e.Coin)
		a.shrink(e.Coin)
		out = append(out, a.crossed(e.Coin)...)
	case core.TradeEvent:
		out = a.settle(e.Time, now, e.Coin)
		out = append(out, a.trade(e)...)
	case core.CtxEvent:
		if e.Coin == core.XMR {
			a.funding, a.oracle = e.Funding, e.Oracle
		}
	case core.TickEvent:
		for _, c := range []string{core.HXMR, core.XMR} {
			out = append(out, a.settle(now-a.Seen, now, c)...)
		}
		a.payFunding(now)
	}
	return out
}

// settle activates, replaces, expires and executes orders up to an exchange time.
func (a *Account) settle(t, now int64, coin string) []core.Event {
	var out []core.Event
	book := a.books[coin]
	keep := a.orders[:0:0]
	for _, o := range a.orders {
		if o.Coin != coin {
			keep = append(keep, o)
			continue
		}
		if !o.ready && t >= o.from && book != nil && (o.until == 0 || o.until > o.from) {
			ev, resting := a.arrive(o, book, now)
			out = append(out, ev...)
			if !resting {
				continue
			}
		}
		if o.until != 0 && t >= o.until {
			if o.next == nil {
				out = append(out, core.OrderEvent{Cloid: o.Cloid, Status: "canceled", Left: 0})
				continue
			}
			o = o.next
			if book == nil {
				keep = append(keep, o)
				continue
			}
			ev, resting := a.arrive(o, book, now)
			out = append(out, ev...)
			if !resting {
				continue
			}
		}
		keep = append(keep, o)
	}
	a.orders = keep
	return out
}

// arrive puts an order on the book. It returns false when nothing rests.
func (a *Account) arrive(o *order, book *core.Book, now int64) ([]core.Event, bool) {
	reject := func(why string) ([]core.Event, bool) {
		return []core.Event{core.OrderEvent{Cloid: o.Cloid, Status: "rejected: " + why}}, false
	}
	// An order that closes a position exactly may be smaller.
	if o.Px*o.Sz < core.MinOrderUSD-0.01 && !(o.ReduceOnly && core.SamePx(o.Sz, math.Abs(a.Bal.Perp))) {
		return reject("below the 10 USD minimum")
	}
	if o.Coin == core.HXMR { // resting spot orders hold their balance
		coins, usd := o.Sz, o.Sz*o.Px
		for _, x := range a.orders {
			if x != o && x.Coin == core.HXMR && x.Side == o.Side && x.ready && x.Cloid != o.Cloid {
				coins += x.Sz
				usd += x.Sz * x.Px
			}
		}
		if o.Side == core.Sell && coins > a.Bal.HXMR+1e-9 || o.Side == core.Buy && usd > a.Bal.USDC {
			return reject("not enough balance")
		}
	}
	if o.Coin == core.XMR && !o.ReduceOnly {
		size := math.Abs(a.Bal.Perp + o.Side.F()*o.Sz)
		if size > math.Abs(a.Bal.Perp) && size*o.Px/leverage > a.Bal.USDC+a.Bal.Perp*(o.Px-a.Bal.PerpEntry) {
			return reject("not enough margin")
		}
	}
	if o.Tif == core.Taker {
		avg, filled := book.Take(o.Side, a.room(o, o.Sz), o.Px)
		if filled <= 0 {
			return reject("no match")
		}
		return []core.Event{
			a.fill(o, avg, filled, now, false),
			core.OrderEvent{Cloid: o.Cloid, Status: "filled"},
		}, false
	}
	if best := first(book.Side(-o.Side)); best.Px > 0 && o.Side.F()*(o.Px-best.Px) > -1e-9 {
		return reject("post-only order would match")
	}
	o.ready, o.ahead = true, book.SizeAt(o.Side, o.Px)
	if a.Drawn {
		o.ahead = a.Ahead / o.Px
	}
	return []core.Event{core.OrderEvent{Cloid: o.Cloid, Status: "open", Left: o.Sz}}, true
}

// leverage is what the XMR perp allows.
const leverage = 5

// room cuts a size to what a reduce-only order may still do.
func (a *Account) room(o *order, sz float64) float64 {
	if o.ReduceOnly {
		return math.Min(sz, math.Max(0, -o.Side.F()*a.Bal.Perp))
	}
	return sz
}

func first(l []core.Level) core.Level {
	if len(l) == 0 {
		return core.Level{}
	}
	return l[0]
}

// shrink: when less size is shown at our price than we thought was ahead of us,
// some of it must have gone.
func (a *Account) shrink(coin string) {
	if a.Drawn {
		return
	}
	b := a.books[coin]
	for _, o := range a.orders {
		if o.Coin != coin || !o.ready {
			continue
		}
		for len(o.went) > 0 && b.Time-o.went[0].at > late {
			o.went = o.went[1:]
		}
		if shown := b.SizeAt(o.Side, o.Px); shown < o.ahead {
			o.went = append(o.went, gone{b.Time, o.ahead - shown})
			o.ahead = shown
		}
	}
}

// crossed fills orders that somebody would have met on the way to a better price, our
// best price first. The books go on showing what we took, because our orders are not
// real, so we remember it for as long as they do.
func (a *Account) crossed(coin string) []core.Event {
	if a.Drawn {
		return nil
	}
	b := a.books[coin]
	taken := map[float64]float64{}
	for px, sz := range a.taken[coin] {
		if shown := math.Max(b.SizeAt(core.Buy, px), b.SizeAt(core.Sell, px)); shown > 0 {
			taken[px] = math.Min(sz, shown)
		}
	}
	a.taken[coin] = taken
	var active []*order
	for _, o := range a.orders {
		if o.Coin == coin && o.ready && b.Time >= o.from && (o.until == 0 || b.Time < o.until) && (o.last == 0 || b.Time <= o.last) {
			active = append(active, o)
		}
	}
	slices.SortStableFunc(active, func(x, y *order) int { return cmp.Compare(y.Side.F()*y.Px, x.Side.F()*x.Px) })
	var out []core.Event
	for _, o := range active {
		sz := 0.0
		for _, l := range b.Side(-o.Side) {
			if o.Side.F()*(l.Px-o.Px) > 1e-9 {
				break
			}
			q := math.Min(l.Sz-taken[l.Px], o.Sz-sz)
			taken[l.Px] += q
			sz += q
		}
		if sz > 1e-12 {
			out = append(out, a.hit(o, sz, b.Time+a.Seen)...)
		}
	}
	return out
}

// hit fills a resting order at its own price.
func (a *Account) hit(o *order, sz float64, at int64) []core.Event {
	var out []core.Event
	if q := a.room(o, sz); q > 0 {
		o.Sz -= q
		out = append(out, a.fill(o, o.Px, q, at, true))
	} else {
		o.Sz = 0 // reduce-only with nothing to reduce: the exchange cancels it
	}
	if o.Sz <= 1e-9 {
		a.drop(o)
		return append(out, core.OrderEvent{Cloid: o.Cloid, Status: "filled"})
	}
	return append(out, core.OrderEvent{Cloid: o.Cloid, Status: "open", Left: o.Sz})
}

// trade lets a public trade hit our orders, best price first.
func (a *Account) trade(t core.TradeEvent) []core.Event {
	var out []core.Event
	left := t.Sz
	for left > 1e-12 {
		var best *order
		for _, o := range a.orders {
			if o.Coin != t.Coin || o.Side == t.Side || !o.ready || t.Time < o.from || o.until != 0 && t.Time >= o.until || o.last != 0 && t.Time > o.last || o.Sz <= 0 {
				continue
			}
			if o.Side.F()*(t.Px-o.Px) > 1e-9 {
				continue // the trade never reached our price
			}
			if best == nil || o.Side.F()*(o.Px-best.Px) > 0 {
				best = o
			}
		}
		if best == nil {
			break
		}
		if a.Drawn || core.SamePx(best.Px, t.Px) { // others at this price go first
			for i := range best.went { // a book was faster than this trade
				if g := &best.went[i]; g.at >= t.Time {
					used := math.Min(g.sz, left)
					g.sz -= used
					left -= used
				}
			}
			used := math.Min(best.ahead, left)
			best.ahead -= used
			left -= used
		}
		if left <= 1e-12 {
			break
		}
		q := math.Min(best.Sz, left)
		left -= q
		out = append(out, a.hit(best, q, t.Time+a.Seen)...)
	}
	return out
}

func (a *Account) drop(o *order) {
	for i, x := range a.orders {
		if x == o {
			a.orders = append(a.orders[:i], a.orders[i+1:]...)
			return
		}
	}
}

func (a *Account) fill(o *order, px, sz float64, at int64, maker bool) core.Event {
	rate := map[bool]map[string]float64{
		true:  {core.HXMR: a.Fees.SpotMaker, core.XMR: a.Fees.PerpMaker},
		false: {core.HXMR: a.Fees.SpotTaker, core.XMR: a.Fees.PerpTaker},
	}[maker][o.Coin]
	a.fillID++
	f := core.Fill{Time: at, Coin: o.Coin, Side: o.Side, Px: px, Sz: sz, Maker: maker, FeeUSD: rate * px * sz, Cloid: o.Cloid, ID: a.fillID}
	if o.Coin == core.HXMR && rate > 0 && o.Side == core.Buy {
		f.FeeBase = rate * sz
	}
	a.Bal.Apply(f)
	a.volume += px * sz
	return core.FillEvent{Fill: f}
}

// payFunding settles funding at each full hour: longs pay shorts when the rate is positive.
func (a *Account) payFunding(now int64) {
	h := now / 3_600_000
	if a.hour != 0 && h > a.hour && a.Bal.Perp != 0 && a.oracle > 0 {
		pay := -a.Bal.Perp * a.oracle * a.funding
		a.Bal.USDC += pay
		a.Funding += pay
	}
	a.hour = h
}

// Open lists the orders that rest or are on their way.
func (a *Account) Open() []core.Order {
	out := make([]core.Order, 0, len(a.orders))
	for _, o := range a.orders {
		x := o.Order
		x.Busy = !o.ready || o.until != 0
		if o.next != nil {
			x.Next = o.next.Sz
		}
		out = append(out, x)
	}
	return out
}

// Balance is what the account holds.
func (a *Account) Balance() core.Balance { return a.Bal }

// Rates are the fees the account pays.
func (a *Account) Rates() core.Fees { return a.Fees }

// Quota is how many actions are left. The exchange gives 10,000 and one more for
// every dollar traded; the simulation has to live with the same.
func (a *Account) Quota() int64 { return 10_000 + int64(a.volume) - a.used }

// Ready and Known are always true: a paper account cannot lose touch with itself.
func (a *Account) Ready() bool { return true }
func (a *Account) Known() bool { return true }

// FundingPaid is the funding received since the start, in USD.
func (a *Account) FundingPaid() float64 { return a.Funding }

func (a *Account) String() string {
	return fmt.Sprintf("%.2f USDC, %.4f HXMR, %.3f XMR perp", a.Bal.USDC, a.Bal.HXMR, a.Bal.Perp)
}
