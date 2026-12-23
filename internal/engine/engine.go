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

// Hold is a limit that somebody asked for.
type Hold struct {
	ID     int64           `json:"id"`
	From   string          `json:"from"` // "you", "agent" or "news"
	Text   string          `json:"text"`
	Limits strategy.Limits `json:"limits"`
	Since  int64           `json:"since"`
	Until  int64           `json:"until,omitempty"` // 0 means until it is taken away
}

// decideEvery is the shortest time between two decisions, ms.
const decideEvery = 100

// New returns an engine without traders.
func New() *Engine {
	return &Engine{Market: market.New(), Guard: risk.New(risk.Wagyu), Purse: risk.New(risk.Issuer{}), parser: feed.NewParser(),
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
	for _, ev := range events {
		if ev = e.clean(now, ev); ev == nil {
			continue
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
	if now-e.last < decideEvery {
		return
	}
	e.last = now
	if e.Ladder != nil && e.Ladder.Step(now, e.Market) {
		e.follow()
	}
	e.money(now)
	market, asked := e.Guard.Limits(), e.asked(now)
	if e.Unguarded {
		market = strategy.Limits{}
	}
	for _, t := range e.Traders {
		lim := market
		if t.Supervised {
			lim = lim.And(asked)
		}
		if t.Follows && e.Ladder != nil && e.Ladder.Rest {
			lim.Pause = true
		}
		if t == e.Main {
			lim = lim.And(e.Purse.Limits())
		}
		t.Decide(now, e.Market, lim)
	}
}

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
	if t == nil || e.Losses == (risk.Losses{}) || !t.Venue.Ready() || e.Market.Problem() != "" {
		return
	}
	price := e.Market.Price()
	profit, xmr := t.Score.Profit(t.Equity(e.Market), price)
	if t.Params.Monero {
		profit = xmr
	}
	today, drawdown := t.Score.Update(now, profit)
	if t.Params.Monero {
		today, drawdown = today*price, drawdown*price
	}
	e.Purse.Account(now, t.Params.Budget, e.Losses, today, drawdown, Room(t.Venue.Balance(), price))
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

// asked combines the limits that people, the agent and the news set, and drops
// those that have ended.
func (e *Engine) asked(now int64) (l strategy.Limits) {
	keep := e.Holds[:0]
	for _, h := range e.Holds {
		if h.Until == 0 || now < h.Until {
			keep = append(keep, h)
			l = l.And(h.Limits)
		}
	}
	e.Holds = keep
	return l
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
