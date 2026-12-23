package engine

import (
	"github.com/fluffypony/wagyubot/internal/core"
)

// Ledger splits every change in equity by its cause. The parts always add up to the
// whole, so the bot can say why it made or lost money.
type Ledger struct {
	Capture float64 `json:"capture"` // HXMR fills against the fair value at that moment
	Premium float64 `json:"premium"` // HXMR held while its premium moved
	Price   float64 `json:"price"`   // Monero exposure while its price moved
	Hedge   float64 `json:"hedge"`   // perp fills against the perp mid
	Funding float64 `json:"funding"`
	Fees    float64 `json:"fees"` // negative

	Volume float64 `json:"volume"` // USD, both markets
	Fills  int     `json:"fills"`  // HXMR fills
	Hedges int     `json:"hedges"`

	fair, perp float64
}

// Total is the profit or loss since the start.
func (l *Ledger) Total() float64 {
	return l.Capture + l.Premium + l.Price + l.Hedge + l.Funding + l.Fees
}

// Mark books what the last price move did to the holdings.
func (l *Ledger) Mark(b core.Balance, fair, perp float64) {
	if fair <= 0 || perp <= 0 {
		return
	}
	if l.perp > 0 {
		k0, k1 := l.fair/l.perp, fair/perp
		l.Price += (b.HXMR*k0 + b.Perp) * (perp - l.perp)
		l.Premium += b.HXMR * perp * (k1 - k0)
	}
	l.fair, l.perp = fair, perp
}

// Fill books an execution. The balance has already changed.
func (l *Ledger) Fill(f core.Fill) {
	l.Volume += f.Px * f.Sz
	switch f.Coin {
	case core.HXMR:
		l.Fills++
		l.Capture += f.Side.F() * f.Sz * (l.fair - f.Px)
		l.Fees -= f.FeeUSD + f.FeeBase*(l.fair-f.Px)
	case core.XMR:
		l.Hedges++
		l.Hedge += f.Side.F() * f.Sz * (l.perp - f.Px)
		l.Fees -= f.FeeUSD
	}
}
