// Package engine runs the market model, the traders and the safety rules in one
// loop. Raw messages go in one at a time; nothing in here reads the clock or waits,
// so a recording always replays to the same result.
package engine

import (
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/risk"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// Engine owns all state. It is not safe for concurrent use.
type Engine struct {
	Market  *market.Market
	Guard   *risk.Guard
	Ladder  *Ladder   // nil when the edge is fixed
	Main    *Trader   // the user's account; it follows the ladder
	Traders []*Trader // everyone, the user's account included
	Holds   []Hold
	// Unguarded switches the safety rules off, to measure in the lab what they cost.
	Unguarded bool

	parser *feed.Parser
	books  map[string]*core.Book
	last   int64 // when we last decided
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
	return &Engine{Market: market.New(), Guard: risk.New(risk.Wagyu), parser: feed.NewParser(), books: map[string]*core.Book{}}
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
		if ev = e.clean(ev); ev == nil {
			continue
		}
		e.Market.Apply(now, ev)
		e.Guard.Apply(now, e.Market, ev)
		for _, t := range e.Traders {
			t.Handle(now, e.Market, ev)
		}
	}
	if now-e.last < decideEvery {
		return
	}
	e.last = now
	if e.Ladder != nil && e.Ladder.Step(now, e.Market) {
		e.Main.Params.Edge = e.Ladder.Edge()
	}
	market, asked := e.Guard.Limits(), e.asked(now)
	if e.Unguarded {
		market = strategy.Limits{}
	}
	for _, t := range e.Traders {
		lim := market
		if t.Supervised {
			lim = lim.And(asked)
		}
		if t == e.Main && e.Ladder != nil && e.Ladder.Rest {
			lim.Pause = true
		}
		t.Decide(now, e.Market, lim)
	}
}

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
func (e *Engine) clean(ev core.Event) core.Event {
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
	return core.BookEvent{Coin: coin, Book: *e.books[coin]}
}
