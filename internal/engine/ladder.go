package engine

import (
	"math"

	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// The edge ladder answers one question all day: how far from the price must an
// order stand to pay, after this user's fees and delay, in the market as it is now?
// Every rung is a paper account that trades the same strategy at its own distance.
// The user's account follows the rung that does best, one step at a time, and
// stops quoting when no rung pays.

// Rung is one distance and the record of what it earned.
type Rung struct {
	Edge   float64 `json:"edge"`   // swings
	Sum    float64 `json:"sum"`    // bps of budget earned here, recent days count most
	Weight float64 `json:"weight"` // days behind Sum
	Profit float64 `json:"profit"` // USD, at the last full hour
	// Prior is what the rung earned a day before anybody ran the bot. It is in the table
	// below, and in what 0.10.0 and older saved. Once no such record can be left, it
	// need not be saved any more.
	Prior float64 `json:"prior,omitempty"`
}

// begin turns the prior into the first days of the record, where it fades like any
// other day. It must not count for ever: the bot would trade on at a loss.
func (r Rung) begin() Rung {
	if r.Prior != 0 {
		r.Sum, r.Weight, r.Prior = r.Sum+r.Prior*priorDays, r.Weight+priorDays, 0
	}
	return r
}

// Pay is what the rung earns, in bps of budget a day.
func (r Rung) Pay() float64 { return r.Sum / r.Weight }

const (
	// priorDays is how many days of trading the prior is worth.
	priorDays = 3
	// ladderHalf is the memory in hours. With less, the bot would rest and start again
	// all the time. With more, a good month would hide for weeks that trading no longer pays.
	ladderHalf = 5 * 24
	// better is how many bps a day a rung further out must earn more before we move
	// there, and how many any rung must earn before a resting bot starts again.
	better = 4
	// closer is the same for a rung further in: paper orders near the price look a
	// little better than real ones do.
	closer = 8
)

// Rungs are the distances we try. The priors are what each earned in a replay of 7 to
// 20 December 2026, with tape.Ahead before our orders.
var Rungs = []Rung{
	{Edge: 1, Prior: -3}, {Edge: 2, Prior: 30}, {Edge: 3.5, Prior: 52}, {Edge: 5, Prior: 61}, {Edge: 7, Prior: 67}, {Edge: 10, Prior: 56}, {Edge: 14, Prior: 35},
}

// Ladder is the set of rungs and the one in use.
type Ladder struct {
	Rungs []Rung `json:"rungs"`
	At    int    `json:"at"`
	Rest  bool   `json:"rest"` // no rung pays
	Hour  int64  `json:"hour"` // the last hour in the books

	Traders []*Trader `json:"-"` // one per rung
}

// NewLadder starts one paper account per rung.
func NewLadder(p strategy.Params, open func(i int, p strategy.Params) *Trader) *Ladder {
	l := &Ladder{Rungs: append([]Rung(nil), Rungs...)}
	for i, r := range l.Rungs {
		l.Rungs[i] = r.begin()
		q := p
		q.Edge = r.Edge
		l.Traders = append(l.Traders, open(i, q))
		if math.Abs(r.Edge-p.Edge) < math.Abs(l.Rungs[l.At].Edge-p.Edge) {
			l.At = i
		}
	}
	return l
}

// Recall takes over what an earlier run learned, when it had the same rungs.
func (l *Ladder) Recall(old Ladder) {
	if len(old.Rungs) != len(l.Rungs) || old.At < 0 || old.At >= len(l.Rungs) {
		return
	}
	for i, r := range old.Rungs {
		if r.Edge != l.Rungs[i].Edge {
			return
		}
	}
	for i, r := range old.Rungs {
		l.Rungs[i] = r.begin()
	}
	l.At, l.Rest, l.Hour = old.At, old.Rest, old.Hour
}

// Step books each full hour and moves at most one rung. It reports whether
// anything changed.
func (l *Ladder) Step(now int64, m *market.Market) bool {
	h := now / 3_600_000
	if h == l.Hour || m.Problem() != "" {
		return false
	}
	// Hours when the bot was off teach nothing.
	learn := h == l.Hour+1
	l.Hour = h
	fade := math.Exp2(-1.0 / ladderHalf)
	for i := range l.Rungs {
		r, t := &l.Rungs[i], l.Traders[i]
		profit := t.Ledger.Total()
		if learn {
			r.Sum = r.Sum*fade + (profit-r.Profit)/t.Params.Budget*1e4
			r.Weight = r.Weight*fade + 1.0/24
		}
		r.Profit = profit
	}
	if !learn {
		return false
	}
	best := 0
	for i, r := range l.Rungs {
		if r.Pay() > l.Rungs[best].Pay() {
			best = i
		}
	}
	at, rest := l.At, l.Rest
	switch gain := l.Rungs[best].Pay() - l.Rungs[at].Pay(); {
	case best > at && gain > better:
		l.At++
	case best < at && gain > closer:
		l.At--
	}
	// Start again only when a rung clearly pays, so that we do not flap.
	if pay := l.Rungs[best].Pay(); l.Rest {
		l.Rest = pay < better
	} else {
		l.Rest = pay < 0
	}
	return at != l.At || rest != l.Rest
}

// Edge is the distance to use now, in swings.
func (l *Ladder) Edge() float64 { return l.Rungs[l.At].Edge }
