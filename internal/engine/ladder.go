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

// Rung is one distance and what it earned.
type Rung struct {
	Edge   float64 `json:"edge"`   // swings
	Prior  float64 `json:"prior"`  // bps of budget a day: 70% of the replay of 9 to 22 December 2026
	Sum    float64 `json:"sum"`    // bps earned here, recent hours count most
	Weight float64 `json:"weight"` // days behind Sum
	Profit float64 `json:"profit"` // USD, at the last full hour
}

// Pay is the best estimate of what the rung earns, in bps of budget a day. Once the
// rung has traded for proof days and lost, that loss is the estimate: the history from
// before release must not keep the bot at a distance that has stopped paying.
func (r Rung) Pay() float64 {
	if r.Weight > proof && r.Sum < 0 {
		return r.Sum / r.Weight
	}
	return (r.Prior*priorDays + r.Sum) / (priorDays + r.Weight)
}

const (
	// priorDays is how much the history before release counts.
	priorDays = 3
	// ladderHalf is the memory of the ladder in hours.
	ladderHalf = 72
	// better is how many bps a day a rung further out must promise before we move there.
	better = 4
	// closer is the same for a rung further in, and only after proof days of trading
	// here: paper orders near the price look a little better than real ones do.
	closer = 8
	proof  = 2
)

// Rungs are the distances we try.
var Rungs = []Rung{
	{Edge: 1, Prior: 20}, {Edge: 2, Prior: 45}, {Edge: 3.5, Prior: 67}, {Edge: 5, Prior: 70}, {Edge: 7, Prior: 65}, {Edge: 10, Prior: 50}, {Edge: 14, Prior: 30},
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
		r.Prior = l.Rungs[i].Prior
		l.Rungs[i] = r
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
	case best < at && gain > closer && l.Rungs[at].Weight > proof:
		l.At--
	}
	// Start again only when a rung clearly pays, and has done so lately, so that we do
	// not flap.
	if r := l.Rungs[best]; l.Rest {
		l.Rest = r.Pay() < better || r.Weight > proof && r.Sum < better*r.Weight
	} else {
		l.Rest = r.Pay() < 0
	}
	return at != l.At || rest != l.Rest
}

// Edge is the distance to use now, in swings.
func (l *Ladder) Edge() float64 { return l.Rungs[l.At].Edge }
