package engine

import "math"

// Score measures an account against the money that was put into it, in dollars and
// in Monero.
type Score struct {
	USD float64 `json:"usd"` // put in, minus taken out
	XMR float64 `json:"xmr"` // the same at the Monero price of each moment

	Peak float64 `json:"peak"` // best profit so far, in the unit that counts
	Day  int64   `json:"day"`  // UTC day of Open
	Open float64 `json:"open"` // profit at the start of that day, in the unit that counts
}

// Deposit books money that came in from outside, or went out when negative.
func (s *Score) Deposit(usd, price float64) {
	if math.Abs(usd) < 1e-9 || price <= 0 {
		return
	}
	s.USD += usd
	s.XMR += usd / price
}

// Profit since the start, in USD and in XMR.
func (s *Score) Profit(equity, price float64) (usd, xmr float64) {
	if price <= 0 {
		return 0, 0
	}
	return equity - s.USD, equity/price - s.XMR
}

// Update follows the best profit and the start of the day, and returns the losses
// against both, in the unit of profit.
func (s *Score) Update(now int64, profit float64) (today, drawdown float64) {
	if day := now / 86_400_000; day != s.Day {
		s.Day, s.Open = day, profit
	}
	s.Peak = math.Max(s.Peak, profit)
	return s.Open - profit, s.Peak - profit
}

// Count starts to measure in the other unit from here on. The profit so far is
// carried over at the present price.
func (s *Score) Count(monero bool, equity, price float64) {
	usd, xmr := s.Profit(equity, price)
	if monero {
		s.XMR = (equity - usd) / price
		xmr = usd / price
		s.Peak, s.Open = xmr, xmr
	} else {
		s.USD = equity - xmr*price
		s.Peak, s.Open = xmr*price, xmr*price
	}
}
