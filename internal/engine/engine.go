// Package engine runs the market model, the traders and the safety rules in one
// loop. Raw messages go in one at a time; nothing in here reads the clock or waits,
// so a recording always replays to the same result.
package engine

import (
	"math"
	"strconv"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/risk"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// Engine owns all state. It is not safe for concurrent use.
type Engine struct {
	Market  *market.Market
	Guard   *risk.Guard // rules about the market, for every trader
	Purse   *risk.Guard // rules about the user's money, for the main account only
	Losses  risk.Losses
	Ladder  *Ladder   // nil when the edge is fixed
	Main    *Trader   // the user's account
	Traders []*Trader // everyone, the user's account included
	Holds   []Hold
	// Live is set when the main account trades for real, so its orders are part of the
	// order book that we see.
	Live bool
	// Asleep is set while the computer is about to sleep or sleeps. Nobody quotes then:
	// every trader takes its quotes down and sends nothing else, except that the main one
	// may be asked for its hedge.
	Asleep bool
	// Sending is set while a person takes HXMR out of the main account. The main account
	// then places nothing, not even a hedge, and HXMR in an offer could not be sent. It is
	// a second reason for a standstill beside Asleep: orders come back when neither holds.
	Sending bool
	since   int64 // when Sending began
	// CallTwin follows its own calls for Monero on paper, and Own is the call of the
	// user's account. Asks says that the user wants calls. Either may be nil.
	CallTwin *CallTwin
	Own      *Call
	Asks     bool
	Rule     CallRule // of both
	// OnFill is called for every fill of every trader.
	OnFill func(*Trader, core.Fill)
	// Unguarded switches the safety rules off, to measure in the lab what they cost.
	Unguarded bool

	parser *feed.Parser
	books  map[string]*core.Book
	own    map[string]ownOrder // our live orders that the books may show
	last   int64               // when we last decided
}

// ownOrder is a live order as we last knew it, and until when it may still be visible.
type ownOrder struct {
	core.Order
	until int64 // 0 while it rests
}

// Who may ask for a hold.
const (
	You   = "you"
	Agent = "agent"
	News  = "news"
)

// Hold is a limit that somebody asked for.
type Hold struct {
	ID     int64           `json:"id"`
	From   string          `json:"from"`           // you, agent or news
	Kind   string          `json:"kind"`           // careful, no_buying, pause or sell
	Text   string          `json:"text"`           // why
	News   string          `json:"news,omitempty"` // the news item behind it
	Limits strategy.Limits `json:"limits"`
	Since  int64           `json:"since"`
	Until  int64           `json:"until,omitempty"` // 0 means until it is taken away
}

// decideEvery is the shortest time between two decisions, ms.
const decideEvery = 100

// New returns an engine without traders.
func New() *Engine {
	return &Engine{Market: market.New(), Guard: risk.New(risk.Wagyu), Purse: risk.New(risk.Issuer{}), parser: feed.NewParser(), Rule: Calling,
		books: map[string]*core.Book{}, own: map[string]ownOrder{}}
}

// Step handles one raw message.
func (e *Engine) Step(r feed.Raw) error {
	events, err := e.parser.Parse(r)
	if err == nil && len(events) > 0 {
		e.Apply(r.T, events)
	}
	return err
}

// Apply handles events that arrived together at a local time.
func (e *Engine) Apply(now int64, events []core.Event) {
	hedge := false
	for _, ev := range events {
		if ev = e.clean(now, ev); ev == nil {
			continue
		}
		switch p := ev.(type) {
		case core.PowerEvent:
			e.Asleep = p.Sleeping
			if e.CallTwin != nil { // what they judged before is old when the computer wakes
				e.CallTwin.Call.up, e.CallTwin.Call.from = false, 0
			}
			if e.Own != nil {
				e.Own.up, e.Own.from = false, 0
			}
		case core.HedgeEvent:
			hedge = true
		case core.SendingEvent:
			e.Sending, e.since = p.Sending, now
		}
		e.Market.Apply(now, ev)
		e.Guard.Apply(now, e.Market, ev)
		for _, t := range e.Traders {
			for _, f := range t.Handle(now, e.Market, ev) {
				if e.OnFill != nil {
					e.OnFill(t, f)
				}
			}
		}
	}
	if e.Asleep { // at once, also for an order that has only now been answered
		for _, t := range e.Traders {
			t.Withdraw(now)
		}
		// An order may have been filled while it came down. A hedge cannot rest, so it
		// leaves nothing behind.
		if hedge && e.Main != nil && !e.Sending {
			e.Main.Hedge(now, e.Market)
		}
		return
	}
	if e.Sending && e.Main != nil {
		e.Main.Withdraw(now)
	}
	// A negative difference means that the clock was corrected. That must not stop us.
	if d := now - e.last; d >= 0 && d < decideEvery {
		return
	}
	e.last = now
	if e.Ladder != nil && e.Ladder.Step(now, e.Market) {
		e.follow()
	}
	e.money(now)
	market, money := e.Guard.Limits(), e.Purse.Limits()
	you, helpers := e.asked(now)
	if e.Unguarded {
		market = strategy.Limits{}
	}
	for _, t := range e.Traders {
		lim := market
		if t.Bound {
			lim = lim.And(money).And(you)
		}
		if t.Supervised {
			lim = lim.And(helpers)
		}
		if t.Follows && e.Ladder != nil && e.Ladder.Rest {
			lim.Pause = true
		}
		if e.Sending && t == e.Main {
			t.Limits = lim // so that the bot can see whether it has to sell
			t.Withdraw(now)
			continue
		}
		t.Decide(now, e.Market, lim)
	}
	e.call(now)
}

// call judges the calls for Monero. The user gets one only with real money, and only
// while the paper twin has proven that they pay.
func (e *Engine) call(now int64) {
	w := e.CallTwin
	if w == nil {
		return
	}
	w.Step(now, e.Market, e.Rule, true)
	if e.Own != nil && !e.Sending { // nobody is asked for Monero while they take some out
		e.Own.Step(now, e.Market, e.Main, e.Rule, e.Asks && e.Live && w.Proven(e.Market))
	}
}

// SendingSince is when the standstill for sending began.
func (e *Engine) SendingSince() int64 { return e.since }

// follow hands the ladder's distance to the traders that use it.
func (e *Engine) follow() {
	for _, t := range e.Traders {
		if t.Follows {
			t.Params.Edge = e.Ladder.Edge()
		}
	}
}

// money applies the loss and margin rules to the user's account.
func (e *Engine) money(now int64) {
	t := e.Main
	if t == nil || e.Losses == (risk.Losses{}) || !t.Venue.Ready() {
		return
	}
	// A one-sided HXMR book gives no worth of the HXMR, so no losses. The hedge can
	// still be judged while the perp has its price.
	p := e.Market.Problem()
	if p != "" && (p != market.OneSided || !e.Market.Perp.Ok()) {
		return
	}
	price, bal := e.Market.Price(), t.Venue.Balance()
	room := Room(bal, price)
	bare := math.Abs(bal.Delta()) * price / math.Max(t.Params.Band*t.Params.Budget, core.MinOrderUSD)
	if p != "" {
		e.Purse.Position(now, room, bare)
		return
	}
	day, total := t.Score.Update(now, t.Score.Profit(t.Equity(e.Market)))
	e.Purse.Account(now, risk.Money{Budget: t.Params.Budget, Day: day, Total: total, Room: room, Bare: bare}, e.Losses)
}

// Room is how far, as a fraction, the Monero price can move against the perp
// position before the exchange closes it. Hyperliquid wants 10% of the position's
// value as margin.
func Room(b core.Balance, price float64) float64 {
	size := math.Abs(b.Perp) * price
	if size == 0 {
		return math.Inf(1)
	}
	free := (b.USDC + b.Perp*(price-b.PerpEntry)) / size
	if b.Perp < 0 {
		return (free - maintenance) / (1 + maintenance)
	}
	return (free - maintenance) / (1 - maintenance)
}

const maintenance = 0.1

// asked combines the limits that the user set, and those of the agent and the news,
// and drops the ones that have ended.
func (e *Engine) asked(now int64) (you, helpers strategy.Limits) {
	keep := e.Holds[:0]
	for _, h := range e.Holds {
		if h.Until != 0 && now >= h.Until {
			continue
		}
		keep = append(keep, h)
		if h.From == You {
			you = you.And(h.Limits)
		} else {
			helpers = helpers.And(h.Limits)
		}
	}
	e.Holds = keep
	return you, helpers
}

// clean merges fast best-price updates into the full book and takes our own live
// orders out of it, so that everything downstream sees only the rest of the market.
func (e *Engine) clean(now int64, ev core.Event) core.Event {
	var coin string
	switch v := ev.(type) {
	case core.BookEvent:
		b := v.Book
		coin, e.books[v.Coin] = v.Coin, &b
	case core.TopEvent:
		if e.books[v.Coin] == nil {
			return nil
		}
		coin = v.Coin
		e.books[coin].SetTop(v)
	case core.LinkEvent:
		if v.Feed == "hyperliquid" && !v.Up {
			clear(e.books)
		}
		return ev
	default:
		return ev
	}
	b := *e.books[coin]
	if e.Live {
		e.remember(now)
		for _, o := range e.own {
			if o.Coin == coin {
				b = b.Without(o.Order)
			}
		}
	}
	return core.BookEvent{Coin: coin, Book: b}
}

// lag is how long a book may still show an order of ours that has gone or moved, ms.
const lag = 1500

func (e *Engine) remember(now int64) {
	seen := map[string]bool{}
	for _, o := range e.Main.Venue.Open() {
		if o.Tif != core.PostOnly {
			continue
		}
		k := o.Cloid + "@" + strconv.FormatFloat(o.Px, 'f', -1, 64)
		seen[k] = true
		e.own[k] = ownOrder{Order: o}
	}
	for k, o := range e.own {
		switch {
		case seen[k]:
		case o.until == 0:
			o.until = now + lag
			e.own[k] = o
		case now > o.until:
			delete(e.own, k)
		}
	}
}
