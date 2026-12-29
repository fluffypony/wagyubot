package main

import (
	"encoding/json"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/feed"
)

// live is a paper account on Hyperliquid's live market, fed by the page's own socket.
// Unlike the program it sees no other exchange, no notice of Wagyu, no news, nothing
// of the bridge or the status page, and not who controls Wagyu's reserve.
type live struct {
	b      *bot
	parser *feed.Parser
	ahead  int64   // how far the exchange's clock is ahead of the browser's, ms
	clock  int     // books that the clock was judged by
	lag    float64 // ms a book takes to reach us
	bookAt int64
	second int64
	early  []core.Event // what came before the first book told the time
}

// trip is what the lab assumes an order or a message to take, ms.
const trip = 450

func newLive(budget float64, level string) *live {
	return &live{b: newBot(budget, level, false), parser: feed.NewParser(), lag: trip}
}

// now is the exchange's time. here is the browser's clock, which may be minutes off.
func (l *live) now(here int64) int64 { return here + l.ahead }

// message takes one frame of the socket.
func (l *live) message(here int64, msg []byte) {
	if src, data := feed.Split(msg); src != "" {
		l.take(here, src, data)
	}
}

// take handles one raw message, as the program's parser knows them.
func (l *live) take(here int64, src string, data json.RawMessage) {
	events, err := l.parser.Parse(feed.Raw{T: l.now(here), Src: src, Data: data})
	if err != nil || len(events) == 0 {
		return
	}
	for _, ev := range events {
		switch v := ev.(type) {
		case core.TradeEvent:
			if v.Coin == core.HXMR {
				l.b.traded(v.Px)
			}
		case core.BookEvent:
			if v.Coin == core.XMR && v.Book.Time != l.bookAt {
				l.bookAt = v.Book.Time
				l.hear(here, v.Book.Time)
			}
		}
	}
	// Until a book has told the time, everything waits. A clock that is wrong would
	// otherwise date the candles, or judge old transfers to be of today.
	if l.clock == 0 {
		l.early = append(l.early, events...)
		return
	}
	events, l.early = append(l.early, events...), nil
	l.b.e.Apply(l.now(here), events)
}

// hear learns from the time of a book how long it took, or how wrong the clock is here.
// A clock within two seconds of the exchange's is taken as right.
func (l *live) hear(here, at int64) {
	d := at - here
	if l.clock < 20 {
		if l.clock == 0 || d+trip > l.ahead {
			l.ahead = d + trip
		}
		if l.clock++; l.clock == 20 && l.ahead > -2000 && l.ahead < 2000 {
			l.ahead = 0
		}
		return
	}
	if late := float64(l.now(here) - at); late > -1000 && late < 5000 {
		l.lag += (late - l.lag) * 0.01
	}
}

// tick is for the page to call four times a second.
func (l *live) tick(here int64) {
	if l.clock == 0 {
		return
	}
	now := l.now(here)
	seen := int64(min(max(l.lag, 100), 2000))
	for _, a := range l.b.accounts {
		a.Seen, a.Latency = seen, seen+100 // an order travels as a book does, and waits for a block
	}
	l.b.e.Apply(now, []core.Event{core.TickEvent{}})
	s := now / 1000
	if s == l.second || l.b.e.Market.Price() == 0 {
		return
	}
	l.second = s
	if l.b.e.OnFill == nil {
		l.b.count(s)
	}
	l.b.watch(s)
	l.b.frame(s)
}
